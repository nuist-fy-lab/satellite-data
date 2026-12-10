"""Read and atomically extend the ERA5 daily NetCDF archive."""
from contextlib import ExitStack
from datetime import date, datetime, timedelta, timezone
import fcntl
import json
import os
from pathlib import Path
import stat
import sys
import tempfile

from netCDF4 import Dataset, num2date
import numpy as np

LAT = np.linspace(60, -60, 481)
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
            levels = np.atleast_1d(axis[:]).astype(int).tolist()
            if len(set(levels)) != len(levels) or not set(levels) <= set(LEVELS):
                raise ValueError("unsupported archive pressure coordinate")
            return name, levels
    raise ValueError("ERA5 pressure levels are missing")


class DataFile:
    def __init__(self, ds, var):
        self.ds = ds
        self.time, self.times = time_axis(ds)
        self.level, self.levels = pressure_axis(ds, var)
        self.data = next((ds[name] for name in (var["cf"], var["upstream"]) if name in ds.variables), None)
        if self.data is None:
            raise ValueError("NetCDF variable is missing")
        self.latitude = axis_indices(ds["latitude"][:], LAT)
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
        self.frames = {}
        for i, (day, hour) in enumerate(self.times):
            for j, level in enumerate(self.levels):
                code = int(self.codes[i, j] if self.level else self.codes[i])
                if code:
                    self.frames[(day, hour, level)] = (i, j, code)

    def read(self, frame):
        i, j, _ = self.frames[frame]
        index = {self.time: i, self.level: j, "latitude": slice(None), "longitude": slice(None)}
        values = self.data[tuple(index[d] for d in self.data.dimensions)]
        if self.data.dimensions.index("latitude") > self.data.dimensions.index("longitude"):
            values = values.T
        return values[np.ix_(self.latitude, self.longitude)].astype(np.float32)


def read_coverage(path, var, day):
    if not path.is_file():
        return set()
    with Dataset(path) as ds:
        source = DataFile(ds, var)
        if any(d != day for d, _ in source.times):
            raise ValueError(f"wrong observation date in {path.name}")
        return {(hour, level) for (_, hour, level) in source.frames}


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
        dims, coverage, chunks = (time, "level", "latitude", "longitude"), (time, "level"), (1, 1, 481, 1440)
        longitudes = np.arange(1440) * .25
    else:
        time = "valid_time"
        axis(ds, time, "i8", int(offset.timestamp()) + hours * 3600,
             units="seconds since 1970-01-01 00:00:00", calendar="proleptic_gregorian", standard_name="time")
        dims, coverage, chunks = (time, "latitude", "longitude"), (time,), (1, 481, 1440)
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
    ds.source = "ECMWF ERA5 reanalysis"
    return field, present


def merge_day(path, var, day, fields):
    path.parent.mkdir(parents=True, exist_ok=True)
    with (path.parent / ".era5-write.lock").open("a") as lock, ExitStack() as resources:
        fcntl.flock(lock, fcntl.LOCK_EX)
        old = DataFile(resources.enter_context(Dataset(path)), var) if path.is_file() else None
        existing = old.frames if old else {}
        if old and any(d != day for d, _ in old.times):
            raise ValueError(f"wrong observation date in {path.name}")
        needed = {frame: value for frame, value in fields.items() if frame not in existing}
        if not needed:
            return 0
        fd, temporary = tempfile.mkstemp(prefix=f".{path.stem}-", suffix=".part", dir=path.parent)
        os.close(fd)
        try:
            with Dataset(temporary, "w", format="NETCDF4") as out:
                data, coverage = daily_file(out, var, day)
                for frame in sorted(existing.keys() | needed.keys()):
                    _, hour, level = frame
                    index = (hour, LEVELS.index(level)) if level else (hour,)
                    if frame in existing:
                        values, code = old.read(frame), existing[frame][2]
                    else:
                        read, code = needed[frame]
                        values = read()
                    if values.shape != (481, 1440):
                        raise ValueError("unexpected ERA5 slab dimensions")
                    data[index] = values
                    coverage[index] = code
            with Dataset(temporary) as checked:
                verified = DataFile(checked, var)
                if set(verified.frames) != existing.keys() | needed.keys():
                    raise ValueError("archive coverage readback mismatch")
            with open(temporary, "rb") as sealed:
                os.fchmod(sealed.fileno(), 0o664)
                os.fsync(sealed.fileno())
            os.replace(temporary, path)
            return len(needed)
        finally:
            Path(temporary).unlink(missing_ok=True)


def reuse_hourly(source, target, var, day, hours):
    key = var["upstream"]
    path = source / "Global_hourly" / "Single_Level" / key / day.strftime("%Y%m%d")
    if not path.is_dir():
        return
    fields = {}
    with ExitStack() as opened:
        for hour in hours:
            candidate = path / f"era5_sl_{key}_global_{day:%Y%m%d}_{hour:02d}.nc"
            if not candidate.is_file():
                continue
            try:
                data = DataFile(opened.enter_context(Dataset(candidate)), var)
                frame = (day, hour, 0)
                if frame not in data.frames:
                    continue
                values = data.read(frame)
            except (OSError, ValueError, KeyError, IndexError, AttributeError):
                continue
            fields[frame] = lambda slab=values: slab, LEGACY
    if fields:
        merge_day(target, var, day, fields)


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
        for var in selected["variables"]:
            todo, held = missing(var, day)
            if held and first_held is None:
                first_held = day
            if not todo:
                continue
            first_hour = min(todo)[0]
            by_hour = {}
            for hour, level in todo:
                by_hour.setdefault(hour, set()).add(level)
            group = by_hour[first_hour]
            levels = sorted(group)
            hours = [hour for hour in selected["hours"] if by_hour.get(hour) == group]
            block_end = day + timedelta(days=1)
            while provider == "cds" and block_end < end and missing(var, block_end)[0] == todo:
                block_end += timedelta(days=1)
            result = {"start": day.isoformat(), "end": block_end.isoformat(), "variable": var,
                      "hours": hours, "levels": levels}
            if first_held is not None:
                result["through"] = first_held.isoformat()
            return result
    return {"start": end.isoformat(), **({"through": first_held.isoformat()} if first_held is not None else {})}


def missing_hours(request, root):
    var = request["variable"]
    day = date.fromisoformat(request["start"])
    covered = read_coverage(daily_path(root, var, day), var, day)
    return [hour for hour in request["hours"] if any((hour, level) not in covered for level in request["levels"])]


def merge_cds(request, root):
    var = request["variable"]
    first, end = date.fromisoformat(request["start"]), date.fromisoformat(request["end"])
    wanted = {(first + timedelta(days=offset), hour, level) for offset in range((end - first).days)
              for hour in request["hours"] for level in request["levels"]}
    written = 0
    with Dataset(request["file"], "r") as ds:
        data = DataFile(ds, var)
        if not wanted <= data.frames.keys():
            raise ValueError("CDS result omitted requested ERA5 fields")
        for day in sorted({frame[0] for frame in wanted}):
            fields = {frame: (lambda f=frame: data.read(f), CDS) for frame in wanted if frame[0] == day}
            written += merge_day(daily_path(root, var, day), var, day, fields)
    return {"written": written}


def merge_gee(request, root):
    var, day = request["variable"], date.fromisoformat(request["start"])
    fields = {}
    for time, path in request["rasters"].items():
        hour = int(time)
        for level in request["levels"]:
            band = var["band"] + (f"_{level}hPa" if level else "")

            def read_raster(filename=path, key=band, pressure=level):
                array = np.load(filename, mmap_mode="r", allow_pickle=False)
                values, mask = array[key], array[key + "_valid"]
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
        old_days = previous.get(identifier, {})
        directory = daily_path(root, var, date(2024, 1, 1)).parent.parent
        suffix = f'.{var["code"]}.nc'
        for year_dir in directory.glob("[0-9][0-9][0-9][0-9]"):
            for path in year_dir.glob(f"{year_dir.name}[0-9][0-9][0-9][0-9]{suffix}"):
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
    return {"files": files, "skipped": skipped}


def main():
    global LEVELS
    request = json.load(sys.stdin)
    LEVELS = tuple(request["archive_levels"])
    root = Path(request["root"])
    if not root.is_dir():
        raise ValueError("ERA5 daily archive directory is unavailable")
    handlers = {"plan": plan, "missing_hours": missing_hours, "cds": merge_cds, "gee": merge_gee, "calendar": calendar_index}
    print(json.dumps(handlers[request["action"]](request, root)))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, KeyError, AttributeError, IndexError, RuntimeError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
