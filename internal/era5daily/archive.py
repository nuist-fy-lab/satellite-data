"""Read and atomically extend the ERA5 daily NetCDF archive."""
from contextlib import ExitStack
from datetime import date, datetime, timedelta, timezone
import fcntl
from heapq import heapify, heappop, heappush, heapreplace
import json
import os
from pathlib import Path
from statistics import median, quantiles
import stat
import sys
import tempfile

from netCDF4 import Dataset, default_fillvals, num2date
import numpy as np

LAT = np.linspace(90, -90, 721)
CENTRE = slice(120, 601)
POLAR = "archive_polar_source"
LON = np.arange(-180, 180, .25)
UTC = timezone.utc
LEVELS = ()
PROVENANCE = "archive_source"
CACHED, GEE, CDS, LEGACY = 1, 2, 3, 4


def daily_path(root, var, day):
    key = var["code"]
    group = "PressureLayer" if var["pressure"] else "SingleLayer"
    path = root / group / key / str(day.year) / f"{day:%Y%m%d}.{key}.nc"
    if not path.resolve().is_relative_to(root.resolve()):
        raise ValueError("ERA5 archive path escaped its root")
    return path


def axis_indices(actual, expected):
    positions = {float(value): pos for pos, value in enumerate(actual)}
    if len(positions) != len(actual):
        raise ValueError("duplicate grid coordinates")
    try:
        return [positions[value] for value in expected]
    except KeyError as error:
        raise ValueError("file does not match the ERA5 archive grid") from error


def time_axis(ds):
    for name in ("valid_time", "time"):
        if name in ds.variables:
            var = ds[name]
            times = num2date(np.atleast_1d(var[:]), var.units, getattr(var, "calendar", "standard"))
            result = []
            for t in times:
                if t.minute or t.second or t.microsecond:
                    raise ValueError("ERA5 archive requires whole UTC hours")
                result.append((date(t.year, t.month, t.day), t.hour))
            if len(result) != len(set(result)):
                raise ValueError("duplicate observation times")
            return name, result
    raise ValueError("ERA5 file is missing its time coordinate")


def pressure_axis(ds, var):
    if not var["pressure"]:
        return None, [0]
    for name in ("level", "pressure_level"):
        if name in ds.variables:
            axis = ds[name]
            if axis.units.lower() not in ("hpa", "millibars", "mbar"):
                raise ValueError("expected pressure coordinates in hPa")
            raw = np.atleast_1d(axis[:])
            if np.ma.is_masked(raw) or not np.isin(raw, LEVELS).all():
                raise ValueError("unsupported archive pressure coordinate")
            levels = raw.astype(int).tolist()
            if len(set(levels)) != len(levels):
                raise ValueError("unsupported archive pressure coordinate")
            return name, levels
    raise ValueError("ERA5 pressure levels are missing")


def experiment_version(value):
    if value is None or np.ma.is_masked(value):
        return ""
    if isinstance(value, bytes):
        value = value.decode("ascii")
    if isinstance(value, (float, np.floating)) and float(value).is_integer():
        value = int(value)
    text = str(value).strip()
    if not text:
        return ""
    if text.isascii() and text.isdigit() and len(text) <= 4:
        return text.zfill(4)
    if len(text) == 4 and text.isascii() and text.isalnum():
        return text
    raise ValueError("invalid ERA5 experiment version")


class DataFile:
    def __init__(self, ds, var):
        self.ds = ds
        self.time, self.times = time_axis(ds)
        self.level, self.levels = pressure_axis(ds, var)
        self.data = next((ds[name] for name in (var["cf"], var["upstream"]) if name in ds.variables), None)
        if self.data is None:
            raise ValueError("NetCDF variable is missing")
        self.regional = len(ds["latitude"]) == 481
        self.latitude = axis_indices(ds["latitude"][:], LAT[CENTRE] if self.regional else LAT)
        self.longitude = axis_indices((np.asarray(ds["longitude"][:]) + 180) % 360 - 180,
                                      (np.arange(1440) * .25 + 180) % 360 - 180 if var["pressure"] else LON)
        dims = {"latitude", "longitude", self.time, self.level}
        if set(self.data.dimensions) - dims:
            raise ValueError("unexpected scientific variable dimensions")
        self.present = ds.variables.get(PROVENANCE)
        if self.present is not None:
            axes = (self.time, self.level) if self.level else (self.time,)
            if self.present.dimensions != axes:
                raise ValueError("invalid archive coverage dimensions")
            self.codes = np.asarray(self.present[:])
        else:
            self.codes = np.full((len(self.times), len(self.levels)) if self.level else (len(self.times),),
                                 CACHED, dtype=np.uint8)
        self.polar = {}
        caps = ds.variables.get(POLAR)
        if caps is not None and (self.regional or caps.shape != self.codes.shape or caps.dimensions != self.present.dimensions):
            raise ValueError("invalid polar provenance")
        polar_codes = np.asarray(caps[:]) if caps is not None else self.codes
        self.frames = {}
        for i, (day, hour) in enumerate(self.times):
            for j, level in enumerate(self.levels):
                code = int(self.codes[i, j] if self.level else self.codes[i])
                if code:
                    self.frames[(day, hour, level)] = (i, j, code)
                    cap = int(polar_codes[i, j] if self.level else polar_codes[i])
                    if not self.regional and cap:
                        self.polar[day, hour, level] = cap

    def versions(self, frame):
        # Load only during merges. Calendar scans need coverage alone.
        if not hasattr(self, "_versions"):
            self._versions = {name: (self.ds[name].dimensions, self.ds[name][...])
                              for name in ("expver", "expver_polar") if name in self.ds.variables}
        i, j, _ = self.frames[frame]
        index = {self.time: i, self.level: j}

        def get(name, default):
            if name not in self._versions:
                return default
            dims, values = self._versions[name]
            if any(dim not in index for dim in dims):
                raise ValueError("unsupported expver dimensions")
            if dims:
                return experiment_version(values[tuple(index[dim] for dim in dims)])
            return experiment_version(np.asanyarray(values)[()])

        centre = get("expver", "")
        return centre, get("expver_polar", centre) if frame in self.polar else ""

    def read(self, frame):
        i, j, _ = self.frames[frame]
        index = {self.time: i, self.level: j, "latitude": slice(None), "longitude": slice(None)}
        values = self.data[tuple(index[d] for d in self.data.dimensions)]
        if self.data.dimensions.index("latitude") > self.data.dimensions.index("longitude"):
            values = values.T
        if self.latitude != list(range(len(self.latitude))) or self.longitude != list(range(1440)):
            values = values[np.ix_(self.latitude, self.longitude)]
        values = values.astype(np.float32, copy=False)
        return values[CENTRE] if not self.regional and frame not in self.polar else values


def read_coverage(path, var, day):
    if not path.is_file():
        return set()
    with Dataset(path) as ds:
        source = DataFile(ds, var)
        if any(d != day for d, _ in source.times):
            raise ValueError(f"wrong observation date in {path.name}")
        return {(hour, level) for (_, hour, level) in source.polar}


def axis(ds, name, dtype, values, **attrs):
    ds.createDimension(name, len(values))
    var = ds.createVariable(name, dtype, (name,))
    var.setncatts(attrs)
    var[:] = values


def daily_file(ds, var, day):
    hours = np.arange(24)
    offset = datetime.combine(day, datetime.min.time(), UTC)
    if var["pressure"]:
        time = "time"
        from_epoch = int((offset - datetime(1900, 1, 1, tzinfo=UTC)).total_seconds()) // 3600
        axis(ds, time, "i4", from_epoch + hours, units="hours since 1900-01-01", calendar="gregorian")
        axis(ds, "level", "i4", LEVELS, units="hPa", positive="down")
        code = ds.createVariable("utc_date", "i4", (time,))
        code.units = "Gregorian_year month day hour"
        code[:] = int(day.strftime("%Y%m%d")) * 100 + hours
        dims, coverage, chunks = (time, "level", "latitude", "longitude"), (time, "level"), (1, 1, 721, 1440)
        longitudes = np.arange(1440) * .25
    else:
        time = "valid_time"
        axis(ds, time, "i8", int(offset.timestamp()) + hours * 3600,
             units="seconds since 1970-01-01 00:00:00", calendar="proleptic_gregorian", standard_name="time")
        dims, coverage, chunks = (time, "latitude", "longitude"), (time,), (1, 721, 1440)
        longitudes = LON
    axis(ds, "latitude", "f8", LAT, units="degrees_north", standard_name="latitude")
    axis(ds, "longitude", "f8", longitudes, units="degrees_east", standard_name="longitude")
    field = ds.createVariable(var["cf"], "f4", dims, zlib=True, complevel=1, shuffle=True, chunksizes=chunks)
    field.units = var["units"]
    field.long_name = var["id"].replace("_", " ")
    present = ds.createVariable(PROVENANCE, "u1", coverage)
    present.long_name = "Source of the archived hourly field"
    present.flag_values = np.arange(5, dtype=np.uint8)
    present.flag_meanings = "missing existing earth_engine cds reused_public_file"
    present[:] = 0
    polar = ds.createVariable(POLAR, "u1", coverage)
    polar.setncatts({k: present.getncattr(k) for k in present.ncattrs()})
    polar.long_name = "Source outside 60S to 60N (both polar caps)"
    polar[:] = 0
    for name, region in (("expver", "60S to 60N"), ("expver_polar", "both polar caps")):
        version = ds.createVariable(name, str, coverage)
        version.long_name = f"ECMWF experiment version ({region})"
        version.comment = "0001 ERA5, 0005 ERA5T, empty if unknown or absent; see archive source flags"
    ds.source = "ECMWF ERA5 reanalysis"
    return field, present, polar


def coverage_masks(frames):
    masks = {}
    for _, hour, level in frames:
        masks[level] = masks.get(level, 0) | (1 << hour)
    return masks


def grib_chunk_writer():
    """Optional fast path for whole global fields during a GRIB merge."""
    if sys.platform != "linux":
        return None
    import ctypes as ct
    try:
        import h5py
        lib = ct.CDLL("libdeflate.so.0")
        alloc = lib.libdeflate_alloc_compressor
        free = lib.libdeflate_free_compressor
        bound = lib.libdeflate_zlib_compress_bound
        compress = lib.libdeflate_zlib_compress
    except (ImportError, OSError, AttributeError, ValueError):
        return None
    ptr, size = ct.c_void_p, ct.c_size_t
    alloc.argtypes, alloc.restype = [ct.c_int], ptr
    free.argtypes, free.restype = [ptr], None
    bound.argtypes, bound.restype = [ptr, size], size
    compress.argtypes, compress.restype = [ptr, ptr, size, ptr, size], size

    def write(path, name, slabs):
        with h5py.File(path, "r+") as ds, ExitStack() as resources:
            field = ds[name]
            # Direct writes bypass HDF5 filters. Match daily_file's exact layout.
            shape = (721, 1440)
            props = field.id.get_create_plist()
            filters = [props.get_filter(i)[0] for i in range(props.get_nfilters())]
            if (field.dtype != np.dtype("f4") or field.chunks != (1,) * (field.ndim - 2) + shape
                    or filters != [h5py.h5z.FILTER_SHUFFLE, h5py.h5z.FILTER_DEFLATE]
                    or field.compression_opts != 1):
                raise ValueError("unexpected daily NetCDF compression layout")
            encoder = alloc(1)
            if not encoder:
                raise MemoryError("cannot allocate GRIB chunk compressor")
            resources.callback(free, encoder)
            buf = np.empty(bound(encoder, int(np.prod(shape)) * field.dtype.itemsize), dtype=np.uint8)
            for index, values in slabs:
                if values.shape != shape or values.dtype != field.dtype:
                    raise ValueError("unexpected global ERA5 slab")
                raw = np.ma.filled(values, default_fillvals["f4"])
                # Shuffle groups the same byte of each float together before DEFLATE.
                shuffled = np.ascontiguousarray(raw).view(np.uint8).reshape(-1, 4).T.copy()
                n = compress(encoder, shuffled.ctypes.data, shuffled.nbytes, buf.ctypes.data, buf.nbytes)
                if not n:
                    raise OSError("daily NetCDF compression failed")
                field.id.write_direct_chunk(index + (0, 0), buf[:n])

    return write


def global_slabs(slabs, old, needed):
    # Read at most one field pair at a time after closing the NetCDF writer.
    for index, frame in slabs:
        if frame not in needed:
            yield index, old.read(frame)
            continue
        read, _ = needed[frame]
        values = read()
        if values.shape != (721, 1440):
            raise ValueError("expected a global GRIB field")
        if old and frame in old.frames:
            # Keep the archived centre including its mask, even for a masked GRIB.
            values = np.ma.filled(values, default_fillvals["f4"])
            values[CENTRE] = np.ma.filled(old.read(frame), default_fillvals["f4"])
        yield index, values


def write_increment(data, index, values, has_centre):
    """Write via netCDF4 and report whether this increment includes both caps."""
    if values.shape not in ((721, 1440), (481, 1440), (240, 1440)):
        raise ValueError("unexpected ERA5 slab dimensions")
    if not has_centre:
        if len(values) == 240:
            raise ValueError("polar supplement requires an existing midlatitude field")
        target = index if len(values) == 721 else index + (CENTRE,)
        data[target] = values
    elif len(values) != 481:
        data[index + (slice(120),)] = values[:120]
        data[index + (slice(601, None),)] = values[-120:]
    return len(values) != 481


def merge_day(path, var, day, fields, versions=None, write_chunks=None):
    path.parent.mkdir(parents=True, exist_ok=True)
    # Shared locks on network filesystems can require a readable descriptor.
    with (path.parent / ".era5-write.lock").open("a+") as lock, ExitStack() as resources:
        # Older writers take the whole directory exclusively. New writers
        # share that gate and serialize updates to the same UTC day only.
        fcntl.flock(lock, fcntl.LOCK_SH)
        days = resources.enter_context((path.parent / ".era5-days.lock").open("a"))
        fcntl.lockf(days, fcntl.LOCK_EX, 1, day.toordinal(), os.SEEK_SET)
        old = DataFile(resources.enter_context(Dataset(path)), var) if path.is_file() else None
        existing = old.frames if old else {}
        if old and any(d != day for d, _ in old.times):
            raise ValueError(f"wrong observation date in {path.name}")
        needed = {frame: value for frame, value in fields.items() if not old or frame not in old.polar}
        if not needed:
            return 0
        fd, temporary = tempfile.mkstemp(prefix=f".{path.stem}-", suffix=".part", dir=path.parent)
        os.close(fd)
        try:
            slabs = []
            with Dataset(temporary, "w", format="NETCDF4") as out:
                data, coverage, polar = daily_file(out, var, day)
                versions_out = np.full(coverage.shape, "", dtype=object)
                caps_out = np.full_like(versions_out, "")
                complete = set(old.polar) if old else set()
                for frame in sorted(existing.keys() | needed.keys()):
                    _, hour, level = frame
                    index = (hour, LEVELS.index(level)) if level else (hour,)
                    direct = write_chunks is not None and (frame in needed or frame in complete)
                    if direct:
                        slabs.append((index, frame))
                    if frame in existing:
                        versions_out[index], caps_out[index] = old.versions(frame)
                        coverage[index] = existing[frame][2]
                        if frame in complete:
                            polar[index] = old.polar[frame]
                        if not direct:
                            target = index if frame in complete else index + (CENTRE,)
                            data[target] = old.read(frame)
                    if frame not in needed:
                        continue
                    centre, caps = versions[frame] if versions else ("", "")
                    read, code = needed[frame]
                    if frame not in existing:
                        coverage[index] = code
                        versions_out[index] = centre
                    if direct or write_increment(data, index, read(), frame in existing):
                        polar[index] = code
                        caps_out[index] = caps
                        complete.add(frame)
                out["expver"][:] = versions_out
                out["expver_polar"][:] = caps_out
            if slabs:
                write_chunks(temporary, var["cf"], global_slabs(slabs, old, needed))
            with Dataset(temporary) as checked:
                verified = DataFile(checked, var)
                if set(verified.frames) != existing.keys() | needed.keys() or set(verified.polar) != complete:
                    raise ValueError("archive coverage readback mismatch")
                if (not np.array_equal(checked["expver"][:], versions_out) or
                        not np.array_equal(checked["expver_polar"][:], caps_out)):
                    raise ValueError("archive expver readback mismatch")
            with open(temporary, "rb") as sealed:
                os.fchmod(sealed.fileno(), 0o664)
                os.fsync(sealed.fileno())
            os.replace(temporary, path)
            directory = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
            if publish_day is not None:
                publish_day(path, var, day, complete)
            return len(needed)
        finally:
            Path(temporary).unlink(missing_ok=True)


def reuse_hourly(source, target, var, day, hours):
    key = var["upstream"]
    path = source / "Global_hourly" / "Single_Level" / key / day.strftime("%Y%m%d")
    if not path.is_dir():
        return
    fields, versions = {}, {}
    with ExitStack() as opened:
        for hour in hours:
            candidate = path / f"era5_sl_{key}_global_{day:%Y%m%d}_{hour:02d}.nc"
            if not candidate.is_file():
                continue
            try:
                data = DataFile(opened.enter_context(Dataset(candidate)), var)
                frame = (day, hour, 0)
                if frame not in data.polar:
                    continue
                values = data.read(frame)
                versions[frame] = data.versions(frame)
            except (OSError, ValueError, KeyError, IndexError, AttributeError):
                continue
            fields[frame] = lambda slab=values: slab, LEGACY
    if fields:
        merge_day(target, var, day, fields, versions)


def cds_rates(capacity):
    # Seconds per request, then seconds per global field. Seed sparse stages
    # with two observations so one interrupted transfer cannot set the policy.
    samples = capacity.get("Samples") or []

    def rate(stage, seed):
        values = [s[stage] / (1 if stage == "Queue" else s["Fields"])
                  for s in samples if s.get(stage, 0) > 0 and s["Fields"] > 0]
        if len(values) < 3:
            values.extend([seed, seed])
        return median(values)

    return rate("Queue", 7457), rate("Process", .114), rate("Download", .268), rate("Archive", .2)


def cds_blocks(variables, day, end, missing, first):
    # Group identical rectangles only. Uneven hourly coverage stays separate.
    groups = {}
    for var in variables:
        todo = first if var is variables[0] else missing(var, day)[0]
        if not todo:
            continue
        until = day + timedelta(days=1)
        while until < end and missing(var, until)[0] == todo:
            until += timedelta(days=1)
        by_hour = {}
        for hour, level in sorted(todo):
            by_hour.setdefault(hour, []).append(level)
        by_levels = {}
        for hour, levels in by_hour.items():
            by_levels.setdefault(tuple(levels), []).append(hour)
        for levels, hours in by_levels.items():
            groups.setdefault(((until - day).days, tuple(hours), levels), []).append(var)
    return [(group, days, list(hours), list(levels))
            for (days, hours, levels), group in groups.items()]


def cds_finish(sizes, rates, capacity):
    """Solve earliest starts under the upstream and waiting limits."""
    queue, process, download, archive = rates
    upstream_limit = capacity.get("UpstreamLimit") or 3
    queue_limit = capacity.get("QueueLimit") or 2
    running = capacity.get("Running") or []
    queued = capacity.get("Queued") or []
    jobs = max(1, len(sizes) + len(running) + len(queued))
    upstream_limit = min(upstream_limit, jobs)
    queue_limit = min(queue_limit, jobs)
    results = [(max(0, job["Fields"] * process - job["Elapsed"]), job["Fields"])
               for job in running]
    upstream = [ready for ready, _ in results] + [0] * max(0, upstream_limit - len(running))
    heapify(upstream)
    waiting = []
    for job in queued:
        start = max(heappop(upstream), queue - job["Elapsed"])
        ready = start + process * job["Fields"]
        heappush(upstream, ready)
        heappush(waiting, start)
        results.append((ready, job["Fields"]))
    for _ in range(max(0, queue_limit - len(waiting))):
        heappush(waiting, 0)
    for fields in sizes:
        submitted = max(upstream[0], waiting[0])
        start = submitted + queue
        ready = start + process * fields
        heapreplace(upstream, ready)
        heapreplace(waiting, start)
        results.append((ready, fields))

    # Shared download bandwidth and a single writer. Each finish time is
    # the minimum satisfying both arrival and resource precedence bounds.
    transfer = merged = 0
    for ready, n in sorted(results):
        transfer = max(ready, transfer) + download * n
        merged = max(transfer, merged) + archive * n
    return merged


def cds_partition(blocks, capacity):
    """Compare balanced partitions over the remaining monthly planning windows."""
    rates = cds_rates(capacity)
    # Include the current job's observed wait as soon as processing starts.
    waits = [s["Queue"] for s in capacity.get("Samples") or [] if s.get("Queue", 0) > 0]
    waits.extend(job["Queue"] for job in capacity.get("Running") or [] if job.get("Queue", 0) > 0)
    scenarios = [rates]
    if len(waits) >= 3:
        upper = quantiles(waits, n=4, method="inclusive")[2]
        if upper > rates[0]:
            scenarios.append((upper, *rates[1:]))
    horizon = max(1, capacity.get("Months", 1))
    variables, days, hours, levels = blocks[0]
    count, per_day = len(variables), len(hours) * len(levels)

    def split(n, parts):
        size, extra = divmod(n, parts)
        return [size + 1] * extra + [size] * (parts - extra)

    # Include other outstanding rectangles (e.g. full-depth geopotential)
    # in the cycle load. Their exact partitions are reconsidered next turn.
    rest = []
    for group, span, times, pressure in blocks[1:]:
        n = len(group) * span * len(times) * len(pressure)
        rest.extend(split(n, (n + 119999) // 120000))

    best = None
    queue_limit = capacity.get("QueueLimit") or 2
    for groups in range(1, count + 1):
        widths = split(count, groups)
        for periods in range(1, days + 1):
            jobs = groups * periods + len(rest)
            queue_waves = (jobs * horizon + queue_limit - 1) // queue_limit
            if best and queue_waves * rates[0] > best[0][0]:
                break
            spans = split(days, periods)
            peak = widths[0] * spans[0] * per_day
            if peak > 120000:
                continue
            sizes = [w * d * per_day for d in spans for w in widths] + rest
            cost = sum(cds_finish(sizes * horizon, scenario, capacity)
                       for scenario in scenarios) / len(scenarios)
            candidate = (cost, jobs, peak, periods), (widths[0], spans[0])
            if best is None or candidate < best:
                best = candidate
    if best is None:
        raise ValueError("no feasible CDS partition")
    return best[1]


def plan(request, root):
    start, end = date.fromisoformat(request["start"]), date.fromisoformat(request["end"])
    selected = request["selection"]
    legacy = Path(request["legacy"]) if request.get("legacy") else None
    provider = request["provider"]
    reserved, external = {}, {}
    for batch in request.get("reserved", []):
        day = max(start, date.fromisoformat(batch["start"]))
        until = min(end, date.fromisoformat(batch["end"]))
        slots = {(hour, level) for hour in batch["hours"] for level in batch["levels"]}
        destination = external if batch.get("external") else reserved
        while day < until:
            destination.setdefault((batch["variable"], day), set()).update(slots)
            day += timedelta(days=1)
    required = {(hour, level) for hour in selected["hours"] for level in selected["levels"]}

    def missing(var, day):
        gee_levels = {0, 500, 850} if var["band"] else set()
        expected = {cell for cell in required if (cell[1] in gee_levels) == (provider == "gee")}
        requested = expected - reserved.get((var["id"], day), set())
        if not requested:
            return set(), set()
        path = daily_path(root, var, day)
        need = requested - read_coverage(path, var, day)
        if need and legacy and not var["pressure"]:
            reuse_hourly(legacy, path, var, day, sorted(hour for hour, _ in need))
            need = requested - read_coverage(path, var, day)
        held = need & external.get((var["id"], day), set())
        return need - held, held

    first_held = None
    for offset in range((end - start).days):
        day = start + timedelta(days=offset)
        for index, var in enumerate(selected["variables"]):
            todo, held = missing(var, day)
            if held and first_held is None:
                first_held = day
            if not todo:
                continue
            if provider == "cds":
                blocks = cds_blocks(selected["variables"][index:], day, end, missing, todo)
                variables, _, hours, levels = blocks[0]
                width, span = cds_partition(blocks, request.get("capacity", {}))
                result = {"variable": var, "variables": variables[:width]}
            else:
                first_hour = min(todo)[0]
                by_hour = {}
                for hour, level in todo:
                    by_hour.setdefault(hour, set()).add(level)
                group = by_hour[first_hour]
                levels = sorted(group)
                hours = [hour for hour in selected["hours"] if by_hour.get(hour) == group]
                span = 1
                result = {"variable": var}
            result.update(start=day.isoformat(), end=(day + timedelta(days=span)).isoformat(),
                          hours=hours, levels=levels)
            if first_held is not None:
                result["through"] = first_held.isoformat()
            return result
    return {"start": end.isoformat(), **({"through": first_held.isoformat()} if first_held is not None else {})}


def missing_hours(request, root):
    var = request["variable"]
    day = date.fromisoformat(request["start"])
    path = daily_path(root, var, day)
    if not path.exists():
        return {"hours": request["hours"]}
    with Dataset(path) as ds:
        source = DataFile(ds, var)
        hours, caps = [], []
        for hour in request["hours"]:
            frames = {(day, hour, level) for level in request["levels"]}
            if not frames <= source.polar.keys():
                hours.append(hour)
                if frames <= source.frames.keys():
                    caps.append(hour)
        return {"hours": hours, "caps": caps}


def _init_grib_worker(convert, parent):
    # The Go controller cancels the Python parent on shutdown. Do not leave
    # orphan writers or open staging descriptors behind on Linux.
    import ctypes
    import signal
    if ctypes.CDLL(None).prctl(1, signal.SIGKILL, 0, 0, 0) != 0 or os.getppid() != parent:
        raise RuntimeError("cannot bind GRIB worker to its parent")
    global _convert_day
    _convert_day = convert


def _run_grib_day(job):
    return _convert_day(job)


def convert_days(convert, jobs):
    # The CLI is single-threaded and no NetCDF handles are open at fork.
    # Share the validated offset index, then use pread and independent NC files.
    workers = min(4, len(jobs), len(os.sched_getaffinity(0))) if sys.platform == "linux" else 1
    if workers < 2:
        return sum(map(convert, jobs))
    import multiprocessing
    from concurrent.futures import ProcessPoolExecutor
    with ProcessPoolExecutor(max_workers=workers, mp_context=multiprocessing.get_context("fork"),
                             initializer=_init_grib_worker, initargs=(convert, os.getpid())) as pool:
        futures = [pool.submit(_run_grib_day, job) for job in jobs]
        try:
            return sum(f.result() for f in futures)
        finally:
            for future in futures:
                future.cancel()


def orient_grib(values, flip_rows, flip_cols, start):
    """Combine the longitude rotation and float32 conversion on regular grids."""
    values = values.reshape(721, 1440)
    if flip_rows:
        values = values[::-1]
    if flip_cols:
        values = values[:, ::-1]
        start = 1439 - start
    if not start:
        return values.astype(np.float32)
    if np.ma.isMaskedArray(values):
        return np.roll(values, -start, axis=1).astype(np.float32)
    result = np.empty((721, 1440), dtype=np.float32)
    result[:, :-start] = values[:, start:]
    result[:, -start:] = values[:, :start]
    return result


def merge_grib(filename, root, variables, wanted):
    import eccodes as ec

    # Index offsets, not grids. CDS may interleave days or pressure levels.
    aliases = {"d2m": "2d", "t2m": "2t"}
    by_name = {aliases.get(v["upstream"], v["upstream"]): v for v in variables}
    offsets, versions = {}, {}
    grids = {}
    with open(filename, "rb") as stream:
        while True:
            msg = ec.codes_grib_new_from_file(stream)
            if msg is None:
                break
            try:
                get = lambda key: ec.codes_get(msg, key)
                name = get("shortName")
                var = by_name.get(aliases.get(name, name))
                if var is None or get("gridType") != "regular_ll":
                    raise ValueError("unexpected GRIB field")
                if (get("Ni"), get("Nj"), get("iDirectionIncrementInDegrees"),
                        get("jDirectionIncrementInDegrees")) != (1440, 721, .25, .25):
                    raise ValueError("expected global ERA5 quarter-degree grid")
                if get("jPointsAreConsecutive") or get("alternativeRowScanning"):
                    raise ValueError("unsupported GRIB scanning mode")
                if (get("typeOfLevel") == "isobaricInhPa") != var["pressure"]:
                    raise ValueError("unexpected GRIB level type")
                level = get("level") if var["pressure"] else 0
                day = date.fromisoformat(str(get("validityDate")))
                hour, minute = divmod(get("validityTime"), 100)
                frame = day, hour, level
                if minute or frame not in wanted or (var["id"], frame) in offsets:
                    raise ValueError("unexpected or duplicate ERA5 GRIB observation")
                grid = (get("latitudeOfFirstGridPointInDegrees"), get("longitudeOfFirstGridPointInDegrees"),
                        get("iScansNegatively"), get("jScansPositively"))
                if grid not in grids:
                    lat, lon, west, north = grid
                    rows = lat + np.arange(721) * (.25 if north else -.25)
                    cols = lon + np.arange(1440) * (-.25 if west else .25)
                    lat_idx = axis_indices(rows, LAT)
                    lon_idx = axis_indices(cols % 360, np.arange(1440) * .25 if var["pressure"] else LON % 360)
                    grids[grid] = (lat_idx[0] != 0, west, lon_idx[0])
                version = ""
                if ec.codes_is_defined(msg, "expver") and not ec.codes_is_missing(msg, "expver"):
                    version = experiment_version(ec.codes_get_string(msg, "expver"))
                versions[var["id"], frame] = (version, version)
                offsets[var["id"], frame] = ec.codes_get_message_offset(msg), ec.codes_get_message_size(msg), grids[grid]
            finally:
                ec.codes_release(msg)
        if len(offsets) != len(wanted) * len(variables):
            raise ValueError("CDS GRIB omitted requested ERA5 fields")

        def read(frame):
            offset, size, (flip_rows, flip_cols, start) = offsets[frame]
            msg = ec.codes_new_from_message(os.pread(stream.fileno(), size, offset))
            try:
                values = ec.codes_get_values(msg)
                if ec.codes_get(msg, "bitmapPresent"):
                    values = np.ma.masked_equal(values, ec.codes_get(msg, "missingValue"))
                return orient_grib(values, flip_rows, flip_cols, start)
            finally:
                ec.codes_release(msg)

        write_chunks = grib_chunk_writer()
        by_day = {}
        for frame in wanted:
            by_day.setdefault(frame[0], []).append(frame)

        def convert(job):
            var, day = job
            fields = {f: (lambda key=(var["id"], f): read(key), CDS) for f in by_day[day]}
            path = daily_path(root, var, day)
            written = merge_day(path, var, day, fields, {f: versions[var["id"], f] for f in fields}, write_chunks)
            if not {(h, l) for _, h, l in fields} <= read_coverage(path, var, day):
                raise ValueError("incomplete global archive after GRIB merge")
            return written

        jobs = [(var, day) for day in sorted(by_day) for var in variables]
        return {"written": convert_days(convert, jobs)}


def merge_cds(request, root):
    var = request["variable"]
    first, end = date.fromisoformat(request["start"]), date.fromisoformat(request["end"])
    wanted = {(first + timedelta(days=offset), hour, level) for offset in range((end - first).days)
              for hour in request["hours"] for level in request["levels"]}
    written = 0
    if request.get("grib"):
        return merge_grib(request["file"], root, request.get("variables") or [var], wanted)
    with Dataset(request["file"], "r") as ds:
        data = DataFile(ds, var)
        if not wanted <= data.frames.keys():
            raise ValueError("CDS result omitted requested ERA5 fields")
        for day in sorted({frame[0] for frame in wanted}):
            fields = {frame: (lambda f=frame: data.read(f), CDS) for frame in wanted if frame[0] == day}
            written += merge_day(daily_path(root, var, day), var, day, fields,
                                 {f: data.versions(f) for f in fields})
    return {"written": written}


def merge_gee(request, root):
    var, day = request["variable"], date.fromisoformat(request["start"])
    fields = {}
    for time, path in request["rasters"].items():
        hour = int(time)
        for level in request["levels"]:
            band = var["band"] + (f"_{level}hPa" if level else "")

            def read_raster(filename=path, key=band, pressure=level):
                files = [filename, filename + ".south"] if filename.endswith(".north") else [filename]
                arrays = [np.load(f, mmap_mode="r", allow_pickle=False) for f in files]
                shape = (120 if len(files) == 2 else 721, 1440)
                if any(a.shape != shape for a in arrays):
                    raise ValueError("unexpected GEE grid")
                values = np.concatenate([a[key] for a in arrays])
                mask = np.concatenate([a[key + "_valid"] for a in arrays])
                if pressure:
                    values, mask = np.roll(values, 720, axis=1), np.roll(mask, 720, axis=1)
                return np.ma.array(values, mask=mask == 0, dtype=np.float32)

            fields[day, hour, level] = read_raster, GEE
    return {"written": merge_day(daily_path(root, var, day), var, day, fields)}


def calendar_stamp(path):
    info = path.stat()
    if not stat.S_ISREG(info.st_mode):
        raise ValueError("not a regular ERA5 archive file")
    return f"{info.st_dev}:{info.st_ino}:{info.st_size}:{info.st_mtime_ns}:{info.st_ctime_ns}"


def calendar_index(request, root):
    previous = request.get("previous") or {}
    files, skipped = {}, 0
    latest = datetime.now(UTC).year
    for var in request["variables"]:
        identifier = var["id"]
        old_days = previous.get(identifier) or {}
        directory = daily_path(root, var, date(2024, 1, 1)).parent.parent
        suffix = f'.{var["code"]}.nc'
        for year_dir in directory.glob("[0-9][0-9][0-9][0-9]"):
            for path in year_dir.glob(f"{year_dir.name}[0-9][0-9][0-9][0-9]{suffix}"):
                old = None
                try:
                    day = date.fromisoformat(path.name.removesuffix(suffix))
                    if not 1940 <= day.year <= latest:
                        continue
                    path = daily_path(root, var, day)
                    key = day.isoformat()
                    stamp = calendar_stamp(path)
                    old = old_days.get(key)
                    if old and old["stamp"] == stamp:
                        entry = old
                    else:
                        masks = {}
                        for hour, level in read_coverage(path, var, day):
                            masks[level] = masks.get(level, 0) | (1 << hour)
                        if calendar_stamp(path) != stamp:
                            skipped += 1
                            if old is not None:
                                files.setdefault(identifier, {})[key] = old
                            continue
                        entry = {"file": str(path.relative_to(root)), "stamp": stamp, "masks": masks}
                    files.setdefault(identifier, {})[key] = entry
                except (OSError, ValueError, KeyError, AttributeError, IndexError, RuntimeError):
                    skipped += 1
                    if old is not None:
                        files.setdefault(identifier, {})[key] = old
    return {"files": files, "skipped": skipped}


# The CLI emits committed days while still holding the writer lock, including
# earlier days of a multi-day batch if a later conversion fails.
publish_day = None


def main():
    global LEVELS, publish_day
    request = json.load(sys.stdin)
    LEVELS = tuple(request["archive_levels"])
    root = Path(request["root"])
    if not root.is_dir():
        raise ValueError("ERA5 daily archive directory is unavailable")
    if request.get("calendar_events"):
        def publish_day(path, var, day, complete):
            entry = {"file": str(path.relative_to(root)), "stamp": calendar_stamp(path),
                     "masks": coverage_masks(complete)}
            # One bounded write keeps concurrent calendar events atomic on the Go pipe.
            event = (json.dumps({"update": {var["id"]: {day.isoformat(): entry}}}) + "\n").encode()
            if len(event) > os.fpathconf(1, "PC_PIPE_BUF") or os.write(1, event) != len(event):
                raise OSError("cannot emit daily calendar update")

    handlers = {"plan": plan, "missing_hours": missing_hours, "cds": merge_cds, "gee": merge_gee, "calendar": calendar_index}
    print(json.dumps(handlers[request["action"]](request, root)))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, KeyError, AttributeError, IndexError, RuntimeError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
