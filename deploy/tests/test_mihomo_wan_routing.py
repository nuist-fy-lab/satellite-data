import importlib.util
from pathlib import Path
import unittest


path = Path(__file__).parents[1] / 'mihomo_wan_routing.py'
spec = importlib.util.spec_from_file_location('mihomo_wan_routing', path)
routing = importlib.util.module_from_spec(spec)
spec.loader.exec_module(routing)


class WANPolicyTest(unittest.TestCase):
    def test_fast_paths_share_slots_with_a_single_probe(self):
        policy = routing.WANPolicy()
        nodes = {'a': ('vwan1', 'vless', 100), 'b': ('vwan7', 'hysteria2', 200),
                 'c': ('vwan6', 'vless', 50), 'd': ('vwan8', 'vless', 50),
                 'down': ('vwan9', 'vless', None)}
        policy.observe({'a': 100, 'b': 90, 'c': 10, 'down': 1000}, 100)
        selected = policy.choose(nodes, 'legacy', 101)
        self.assertEqual(len(selected), 6)
        self.assertIn('a', selected)
        self.assertIn('b', selected)
        self.assertEqual(sum(n in ('c', 'd') for n in selected), 1)
        self.assertNotIn('down', selected)
        self.assertNotEqual(policy.choose(nodes, 'legacy', 162)[0], selected[0])
        self.assertEqual(policy.choose({'down': nodes['down']}, 'legacy', 165), ['legacy'] * 6)

    def test_move_only_one_healthy_slot_but_replace_dead_slots_immediately(self):
        current = {'s1': 'lost', 's2': 'a', 's3': 'b', 's4': 'lost'}
        self.assertEqual(routing.slot_changes(current, ['a'] * 4, {'a', 'b'}, 'legacy'),
                         {'s4': 'a', 's1': 'a', 's3': 'a'})
        self.assertEqual(len(routing.slot_changes(current, ['x'] * 4, {'a', 'b', 'lost', 'x'}, 'legacy')), 1)

    def test_reanalysis_explores_and_follows_new_measurements(self):
        nodes = {str(i): ('vwan' + str(i % 9 + 1), 'hysteria2', i) for i in range(18)}
        policy = routing.WANPolicy(initial_probes=True)
        first = policy.choose(nodes, 'original', 100)
        self.assertEqual(len(set(first)), 6)
        self.assertFalse(set(first) & set(policy.choose(nodes, 'original', 115)))
        policy.observe({'0': 100, '1': 900}, 116)
        self.assertEqual(policy.choose(nodes, 'original', 117).count('1'), 5)
        policy.observe({'0': 2000, '1': 70}, 199)
        self.assertEqual(policy.choose(nodes, 'original', 200).count('0'), 5)

    def test_gee_uses_load_and_limits_stalled_paths_to_one_probe(self):
        policy = routing.WANPolicy(initial_probes=True, by_capacity=True)
        nodes = {'a': ('vwan1', 'vless', 10), 'b': ('vwan7', 'hysteria2', 100),
                 'c': ('vwan8', 'hysteria2', 200)}
        policy.observe_capacity({'a': (0, 4), 'b': (240, 2), 'c': (420, 4)}, 100)
        selected = policy.choose(nodes, 'original', 101)
        self.assertEqual(selected.count('a'), 1)
        self.assertGreater(selected.count('c'), selected.count('b'))

    def test_build_follows_existing_rule_and_does_not_rewrite_fallback(self):
        base = '''mixed-port: 17890
proxy-providers:
  original-provider:
    type: http
    path: ./provider.yaml
proxy-groups:
  - name: east-hpc
    type: load-balance
    use: [original-provider]
rules:
  - MATCH,east-hpc
'''
        cfg, providers = routing.build_config(base, [1, 7])
        self.assertEqual(providers, ['sat-wan-1', 'sat-wan-7'])
        self.assertIn('path: ./provider.yaml\n  sat-wan-1:', cfg)
        self.assertIn('interface-name: macvlan7', cfg)
        self.assertIn('  - name: east-hpc\n    type: load-balance', cfg)
        self.assertIn('  - MATCH,sat-wan-outbound', cfg)
        self.assertIn('    proxies: ["sat-wan-adaptive", "east-hpc"]', cfg)
        self.assertEqual(cfg.count('default-selected: east-hpc'), 6)
        self.assertIn('DOMAIN,earthengine.googleapis.com,sat-gee-crm-adaptive', cfg)
        self.assertIn('DOMAIN,object-store.os-api.cci1.ecmwf.int,sat-cds-crm-adaptive', cfg)
        self.assertEqual(cfg.count('default-selected: REJECT'), 6)
        self.assertEqual(cfg.count('default-selected: sat-wan-outbound'), 6)
        old = cfg.replace('proxies: [REJECT]', 'proxies: [sat-wan-outbound]').replace(
            'default-selected: REJECT', 'default-selected: sat-wan-outbound')
        self.assertEqual(routing.restrict_gee_fallback(old), cfg)
        self.assertEqual(cfg.count('filter: "CRM-(HY2|Reality)$"'), 12)
