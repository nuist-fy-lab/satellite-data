"""Configure and tune the dedicated iStoreOS proxy's WAN path weights."""
import argparse
from collections import Counter
import json
import math
import os
from pathlib import Path
import re


GROUP = 'sat-wan-adaptive'
OUTBOUND = 'sat-wan-outbound'
SLOTS = tuple('sat-wan-slot-' + str(i) for i in range(1, 7))
HEALTH_URL = 'https://www.gstatic.com/generate_204'
DECISION_INTERVAL = 15
PROBE_INTERVAL = 60
FRESH_INTERVAL = 120
KINDS = frozenset(('vless', 'hysteria2'))
CRM = re.compile(r'CRM-(HY2|Reality)$')
GEE_FALLBACK = 'REJECT'
REANALYSIS_HOSTS = {
    'gee': ('earthengine.googleapis.com', 'oauth2.googleapis.com'),
    'cds': ('object-store.os-api.cci1.ecmwf.int', 'object-store.os-api.cci2.ecmwf.int'),
}
REANALYSIS_GROUPS = {
    source: ('sat-' + source + '-crm-adaptive', tuple('sat-' + source + '-crm-slot-' + str(i) for i in range(1, 7)))
    for source in REANALYSIS_HOSTS
}


def wan_nodes(providers):
    """Return only tagged provider variants with the expected physical binding."""
    result = {}
    for name, provider in providers.items():
        number = re.fullmatch(r'sat-wan-([1-9])', name)
        if number is None:
            continue
        wan = 'vwan' + number[1]
        for node in provider.get('proxies') or []:
            protocol = node['type'].lower()
            if protocol not in KINDS or node.get('interface') != 'macvlan' + number[1]:
                continue
            health = node.get('extra', {}).get(HEALTH_URL, {})
            history = health.get('history') or []
            delay = history[-1].get('delay', 0) if history else 0
            result[node['name']] = (wan, protocol, delay if health.get('alive') and delay > 0 else None)
    return result


class WANPolicy:
    def __init__(self, initial_probes=False, by_capacity=False):
        self.observed = {}
        self.last_probe = {}
        self.probe = None
        self.probe_until = 0
        self.initial_probes = initial_probes
        self.by_capacity = by_capacity
        self.capacity = {}

    def observe(self, speeds, now):
        self.observed = {node: sample for node, sample in self.observed.items()
                         if now - sample[0] < FRESH_INTERVAL}
        for node, speed in speeds.items():
            if speed > 0:
                at, previous = self.observed.get(node, (now, speed))
                weight = 1 - math.exp(-(now - at) / 20)
                self.observed[node] = (now, previous + weight * (speed - previous))

    def observe_capacity(self, samples, now):
        # Use all active GEE connections, including ones that received no bytes.
        # Avoid basing a path's allocation on one response's arrival time.
        self.capacity = {name: value for name, value in self.capacity.items()
                         if now - value[0] < FRESH_INTERVAL}
        for name, (speed, active) in samples.items():
            at, old_speed, old_active = self.capacity.get(name, (now - 20, speed, active))
            weight = 1 - math.exp(-(now - at) / 20)
            self.capacity[name] = (now, old_speed + weight * (speed - old_speed),
                                   old_active + weight * (active - old_active))

    def choose(self, nodes, fallback, now):
        healthy = {name: info for name, info in nodes.items() if info[2] is not None}
        self.last_probe = {key: at for key, at in self.last_probe.items() if key in nodes}
        if not healthy:
            return [fallback] * len(SLOTS)
        observed = self.capacity if self.by_capacity else self.observed
        fresh = any(name in observed and now - observed[name][0] < FRESH_INTERVAL for name in healthy)
        if self.initial_probes and not fresh:
            probes = sorted(healthy, key=lambda name: (self.last_probe.get(name, 0), healthy[name][2], name))[:len(SLOTS)]
            for name in probes:
                self.last_probe[name] = now
            return [probes[i % len(probes)] for i in range(len(SLOTS))]
        tested = {name: observed[name][1] for name in healthy
                  if name in observed and now - observed[name][0] < FRESH_INTERVAL}
        if self.by_capacity:
            tested = {name: value / max(observed[name][2], 1) for name, value in tested.items() if value > 0}
        if tested:
            fastest = max(tested.values())
            scores = {name: value for name, value in tested.items() if value >= fastest * 0.60}
        else:
            best = min(healthy, key=lambda name: (healthy[name][2], name))
            scores = {best: 1}
        rest = healthy.keys() - scores.keys()
        if not rest:
            self.probe = None
        elif self.probe not in rest or now >= self.probe_until:
            self.probe = min(rest, key=lambda name: (self.last_probe.get(name, 0), healthy[name][2], name))
            self.last_probe[self.probe] = now
            self.probe_until = now + PROBE_INTERVAL
        selected = [self.probe] if self.probe else []
        paths, wans = Counter(), Counter()

        def score(name):
            if self.by_capacity and name in tested:
                # Back off once assignments exceed the path's observed load.
                over = max(0, paths[name] + 1 - observed[name][2])
                return (tested[name] / (1 + 0.5 * over + 0.35 * wans[healthy[name][0]]), -healthy[name][2], name)
            return (scores[name] / (1 + 0.5 * paths[name] + 0.25 * wans[healthy[name][0]]), -healthy[name][2], name)

        for _ in range(len(SLOTS) - len(selected)):
            best = max(scores, key=score)
            selected.append(best)
            paths[best] += 1
            wans[healthy[best][0]] += 1
        return selected


def slot_changes(current, planned, healthy, fallback):
    """Replace unhealthy assignments immediately, otherwise move one slot per cycle."""
    target = Counter(planned)
    keep = Counter()
    changes = {}
    excess = []
    for slot, node in current.items():
        if keep[node] < target[node]:
            keep[node] += 1
        elif node != fallback and node not in healthy:
            excess.insert(0, (slot, True))
        else:
            excess.append((slot, False))
    deficit = list((target - keep).elements())
    moved = False
    for (slot, dead), node in zip(excess, deficit):
        if not dead and moved:
            break
        changes[slot] = node
        moved = moved or not dead
    return changes


def restrict_gee_fallback(config):
    """Keep GEE inside the VWAN-bound CRM provider variants."""
    pattern = r'(?m)^[ \t]*- name: sat-gee-crm-slot-[1-6][ \t]*\n(?:[^\n]*\n)*?(?=^[ \t]*- name:|^rules:)'

    def replace(match):
        return (match[0].replace('proxies: [' + OUTBOUND + ']', 'proxies: [' + GEE_FALLBACK + ']')
                        .replace('default-selected: ' + OUTBOUND, 'default-selected: ' + GEE_FALLBACK))

    result, count = re.subn(pattern, replace, config)
    if count != len(SLOTS):
        raise ValueError('expected six GEE CRM selector groups')
    return result


def add_reanalysis_groups(config, providers):
    """Use independent WAN allocations for GEE and the CDS result object store."""
    if config.count('\nproxy-groups:\n') != 1 or config.count('\nrules:\n') != 1:
        raise ValueError('expected the dedicated proxy groups and rules')
    group_indent = re.search(r'\nproxy-groups:\n( *)- ', config)[1]
    rule_indent = re.search(r'\nrules:\n( *)- ', config)[1]
    groups, rules = [], []
    for source, (group, slots) in REANALYSIS_GROUPS.items():
        if group in config:
            raise ValueError('reanalysis WANs are already configured')
        groups.extend(['  - name: ' + group, '    type: load-balance', '    strategy: round-robin',
                       '    proxies: ' + json.dumps(slots)])
        fallback = GEE_FALLBACK if source == 'gee' else OUTBOUND
        for slot in slots:
            groups.extend(['  - name: ' + slot, '    type: select', '    proxies: [' + fallback + ']',
                           '    default-selected: ' + fallback, '    use: ' + json.dumps(providers),
                           '    filter: ' + json.dumps(CRM.pattern)])
        rules.extend(rule_indent + '- DOMAIN,' + host + ',' + group for host in REANALYSIS_HOSTS[source])
    groups = [group_indent + line[2:] for line in groups]
    return (config.replace('\nproxy-groups:\n', '\nproxy-groups:\n' + '\n'.join(groups) + '\n', 1)
                  .replace('\nrules:\n', '\nrules:\n' + '\n'.join(rules) + '\n', 1))


def build_config(original, wans):
    if not wans or any(n < 1 or n > 9 for n in wans):
        raise ValueError('at least one VWAN from 1 to 9 is required')
    if GROUP in original or 'sat-wan-' in original:
        raise ValueError('adaptive WANs are already configured')
    catch_all = list(re.finditer(r'(?m)^(\s*?-\s*MATCH,)\s*([A-Za-z0-9_-]+)\s*$', original))
    if len(catch_all) != 1 or original.count('\nproxy-providers:\n') != 1 or original.count('\nproxy-groups:\n') != 1:
        raise ValueError('expected the dedicated proxy config with one final MATCH rule')
    rule = catch_all[0]
    fallback = rule[2]
    if not re.search(r'(?m)^\s*-\s*name:\s*["\']?' + re.escape(fallback) + r'["\']?\s*$', original):
        raise ValueError('existing fallback group was not found')
    result = original[:rule.start(2)] + OUTBOUND + original[rule.end(2):]
    providers = []
    for n in sorted(set(wans)):
        name = 'sat-wan-' + str(n)
        providers.append(name)
        result = result.replace('\nproxy-groups:\n', '''
  {name}:
    type: file
    path: ./wan-providers/{name}.yaml
    interval: 90
    health-check:
      enable: true
      url: {url}
      expected-status: 204
      interval: 30
      lazy: false
    override:
      interface-name: macvlan{n}
      ip-version: ipv4
      additional-prefix: "{name} / "

proxy-groups:
'''.format(name=name, url=HEALTH_URL, n=n), 1)
    groups = ['  - name: ' + OUTBOUND, '    type: fallback', '    url: ' + HEALTH_URL,
              '    expected-status: 204', '    interval: 30', '    lazy: false',
              '    proxies: ' + json.dumps((GROUP, fallback)),
              '  - name: ' + GROUP, '    type: load-balance', '    strategy: round-robin',
              '    proxies: ' + json.dumps(SLOTS)]
    for slot in SLOTS:
        groups += ['  - name: ' + slot, '    type: select', '    proxies: [' + fallback + ']',
                   '    default-selected: ' + fallback, '    use: ' + json.dumps(providers)]
    result = result.replace('\nproxy-groups:\n', '\nproxy-groups:\n' + '\n'.join(groups) + '\n', 1)
    return add_reanalysis_groups(result, providers), providers


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', type=Path, required=True)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('wans', type=int, nargs='+')
    args = parser.parse_args()
    os.umask(0o077)
    output = args.output
    parent = output.parent
    if not parent.is_dir() or parent.stat().st_mode & 0o077:
        parser.error('output must be in a private directory')
    if output.exists():
        parser.error('output must be a new file')
    cfg, names = build_config(args.base.read_text(), args.wans)
    links = parent / 'wan-providers'
    links.mkdir(mode=0o700, exist_ok=True)
    if links.is_symlink():
        parser.error('wan-providers must be a real directory')
    for name in names:
        path = links / (name + '.yaml')
        if path.is_symlink():
            if os.readlink(str(path)) != '../provider.yaml':
                parser.error('unexpected provider link')
        else:
            path.symlink_to('../provider.yaml')
    with output.open('x') as file:
        file.write(cfg)


if __name__ == '__main__':
    main()
