"""Exercise batch planning and concurrent-safe incremental NetCDF writes."""
from datetime import date
from pathlib import Path
from tempfile import TemporaryDirectory
import fcntl
import unittest
from unittest.mock import patch

from netCDF4 import Dataset
import numpy as np

import archive


DAY = date(2024, 2, 29)
BLH = {"id": "boundary_layer_height", "code": "BLH", "cf": "BLH", "upstream": "blh",
       "units": "m", "band": "boundary_layer_height", "pressure": False}
Q = {"id": "specific_humidity", "code": "Q", "cf": "Q", "upstream": "q",
     "units": "kg kg**-1", "band": "specific_humidity", "pressure": True}


class DailyERA5Test(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        archive.LEVELS = (100, 500, 850, 1000)
        self.field = np.arange(721 * 1440, dtype=np.float32).reshape(721, 1440)

    def put(self, var, hour, level, slab, source):
        path = archive.daily_path(self.root, var, DAY)
        return archive.merge_day(path, var, DAY, {(DAY, hour, level): (lambda: slab, source)})

    def plan(self, var, hours, levels, end="2024-03-01"):
        return archive.plan({"provider": "gee", "selection": {"variables": [var], "hours": hours, "levels": levels},
                             "start": DAY.isoformat(), "end": end}, self.root)

    def test_shared_archive_lock_uses_readable_descriptor(self):
        flock = fcntl.flock

        def require_readable(file, operation):
            self.assertEqual(operation, fcntl.LOCK_SH)
            self.assertTrue(file.readable())
            return flock(file, operation)

        with patch.object(fcntl, "flock", side_effect=require_readable) as locked:
            self.assertEqual(self.put(BLH, 0, 0, self.field, archive.CDS), 1)
            locked.assert_called_once()

    def test_add_hour_and_preserve_earlier_values_on_duplicate(self):
        self.assertEqual(self.put(BLH, 12, 0, self.field, archive.GEE), 1)
        self.assertEqual(self.plan(BLH, [0, 12], [0])["hours"], [0])
        self.assertEqual(self.put(BLH, 12, 0, self.field + 100, archive.CDS), 0)
        missing = np.ma.masked_array(self.field.copy(), mask=np.zeros(self.field.shape, dtype=bool))
        missing.mask[0, 0] = True
        self.assertEqual(self.put(BLH, 0, 0, missing, archive.CDS), 1)
        path = archive.daily_path(self.root, BLH, DAY)
        with Dataset(path) as data:
            self.assertEqual(data["BLH"].shape, (24, 721, 1440))
            np.testing.assert_array_equal(data["BLH"][12], self.field)
            self.assertTrue(data["BLH"][0, 0, 0] is np.ma.masked)
            self.assertEqual(list(data[archive.PROVENANCE][[0, 12]]), [archive.CDS, archive.GEE])
        self.assertEqual(self.plan(BLH, [0, 12], [0]), {"start": "2024-03-01"})
        indexed = archive.calendar_index({"variables": [BLH]}, self.root)
        self.assertEqual(indexed["skipped"], 0)
        self.assertEqual(indexed["files"][BLH["id"]][DAY.isoformat()]["masks"], {0: (1 << 12) | 1})

    def test_calendar_index_reads_only_new_or_changed_files(self):
        self.put(BLH, 12, 0, self.field, archive.GEE)
        self.put(Q, 0, 500, self.field, archive.CDS)
        first = archive.calendar_index({"variables": [BLH, Q]}, self.root)["files"]
        self.put(Q, 23, 850, self.field, archive.CDS)
        with patch.object(archive, "read_coverage", wraps=archive.read_coverage) as read:
            next_index = archive.calendar_index({"variables": [BLH, Q], "previous": first}, self.root)["files"]
            read.assert_called_once_with(archive.daily_path(self.root, Q, DAY), Q, DAY)
        self.assertEqual(first[BLH["id"]], next_index[BLH["id"]])
        self.assertEqual(next_index[Q["id"]][DAY.isoformat()]["masks"], {500: 1, 850: 1 << 23})
        archive.daily_path(self.root, Q, DAY).unlink()
        remaining = archive.calendar_index({"variables": [BLH, Q], "previous": next_index}, self.root)["files"]
        self.assertEqual(remaining, {BLH["id"]: first[BLH["id"]]})

    def test_pressure_gaps_are_not_downloaded_as_a_cartesian_product(self):
        self.put(Q, 0, 500, self.field, archive.CDS)
        self.put(Q, 12, 850, self.field + 2, archive.CDS)
        job = self.plan(Q, [0, 12], [500, 850])
        self.assertEqual(job["levels"], [850])
        self.assertEqual(job["hours"], [0])
        self.put(Q, 0, 850, self.field + 3, archive.GEE)
        job = self.plan(Q, [0, 12], [500, 850])
        self.assertEqual(job["levels"], [500])
        self.assertEqual(job["hours"], [12])

    def test_plan_skips_reserved_cells_and_finds_later_gaps(self):
        start = DAY.isoformat()
        request = {"provider": "gee", "start": start, "end": "2024-03-02",
                   "selection": {"variables": [Q], "hours": [0, 12], "levels": [500, 850]},
                   "reserved": [{"start": start, "end": "2024-03-01", "variable": Q["id"],
                                 "hours": [0], "levels": [500, 850]}]}
        batch = archive.plan(request, self.root)
        self.assertEqual((batch["start"], batch["hours"]), (start, [12]))
        request["reserved"][0]["hours"].append(12)
        batch = archive.plan(request, self.root)
        self.assertEqual((batch["start"], batch["hours"]), ("2024-03-01", [0, 12]))

    def test_independent_plans_split_layers_and_wait_for_shared_fields(self):
        start = DAY.isoformat()
        request = {"start": start, "end": "2024-03-02", "provider": "gee",
                   "selection": {"variables": [Q], "hours": [0, 12], "levels": [100, 500, 850, 1000]}}
        self.assertEqual(archive.plan(request, self.root)["levels"], [500, 850])
        request["provider"] = "cds"
        request["field_limit"] = self.ACCEPTED
        self.assertEqual(archive.plan(request, self.root)["levels"], [100, 1000])
        # An old full-depth CDS batch reserves both kinds of fields.
        request["reserved"] = [{"start": start, "end": "2024-03-01", "variable": Q["id"],
                                "hours": [0, 12], "levels": [100, 500, 850, 1000]}]
        request["provider"] = "gee"
        batch = archive.plan(request, self.root)
        self.assertEqual((batch["start"], batch["levels"]), ("2024-03-01", [500, 850]))
        self.assertNotIn("through", batch)
        request["reserved"][0]["external"] = True
        batch = archive.plan(request, self.root)
        self.assertEqual((batch["start"], batch["through"]), ("2024-03-01", start))
        request["reserved"][0]["end"] = "2024-03-02"
        self.assertEqual(archive.plan(request, self.root), {"start": "2024-03-02", "through": start})

    def test_mask_and_pressure_grid_survive_gee_conversion(self):
        array = np.empty(self.field.shape, dtype=[("specific_humidity_500hPa", "f4"),
                                                  ("specific_humidity_500hPa_valid", "f4")])
        array["specific_humidity_500hPa"] = self.field
        array["specific_humidity_500hPa_valid"] = 1
        array["specific_humidity_500hPa_valid"][9, 10] = 0
        raster = self.root / "12.npy"
        np.save(raster, array)
        archive.merge_gee({"variable": Q, "start": DAY.isoformat(), "levels": [500],
                           "rasters": {"12": str(raster)}}, self.root)
        path = archive.daily_path(self.root, Q, DAY)
        with Dataset(path) as data:
            np.testing.assert_array_equal(data["longitude"][:], np.arange(1440) * .25)
            output = data["Q"][12, archive.LEVELS.index(500)]
            self.assertTrue(output.mask[9, 730])
            np.testing.assert_array_equal(output[0], np.roll(self.field[0], 720))


    def test_polar_increment_keeps_regional_values_and_partial_hours(self):
        path = archive.daily_path(self.root, BLH, DAY)
        path.parent.mkdir(parents=True)
        with Dataset(path, "w") as ds:
            archive.axis(ds, "valid_time", "i4", [0, 1], units="hours since 2024-02-29")
            archive.axis(ds, "latitude", "f8", archive.LAT[120:601])
            archive.axis(ds, "longitude", "f8", archive.LON)
            ds.createVariable("expver", str, ("valid_time",))[:] = np.array(["0001", "0005"], dtype=object)
            ds.createVariable("BLH", "f4", ("valid_time", "latitude", "longitude"))[:] = 17
        self.assertFalse(archive.read_coverage(path, BLH, DAY))
        request = dict(variable=BLH, start=DAY.isoformat(), hours=[0, 1, 2], levels=[0])
        self.assertEqual(archive.missing_hours(request, self.root)["caps"], [0, 1])
        name = str(self.root / "00.npy.north")
        for suffix, value in [("", 2), (".south", 3)]:
            array = np.ones((120, 1440), dtype=[(BLH["band"], "f4"), (BLH["band"] + "_valid", "u1")])
            array[BLH["band"]] = value
            with open(name + suffix, "wb") as output:
                np.save(output, array)
        archive.merge_gee(dict(request, rasters={"0": name}), self.root)
        with Dataset(path) as ds:
            self.assertEqual(ds["expver"][:2].tolist(), ["0001", "0005"])
            self.assertEqual(ds["expver_polar"][:2].tolist(), ["", ""])
            np.testing.assert_array_equal(ds["BLH"][0, :120], 2)
            np.testing.assert_array_equal(ds["BLH"][0, 601:], 3)
            np.testing.assert_array_equal(ds["BLH"][:2, 120:601], 17)
            self.assertEqual(ds[archive.POLAR][:2].tolist(), [archive.GEE, 0])
        self.assertEqual(archive.read_coverage(path, BLH, DAY), {(0, 0)})
        self.assertEqual(archive.missing_hours(request, self.root)["caps"], [1])

    def test_single_expver_survives_increment(self):
        path = archive.daily_path(self.root, BLH, DAY)
        self.put(BLH, 0, 0, self.field, archive.CDS)
        with Dataset(path, "a") as ds:
            ds["expver"][0] = "0001"
            ds["expver_polar"][0] = "0005"
        self.put(BLH, 1, 0, self.field, archive.GEE)
        with Dataset(path) as ds:
            self.assertEqual(ds["expver"].dimensions, ("valid_time",))
            self.assertEqual(ds["expver"][:2].tolist(), ["0001", ""])
            self.assertEqual(ds["expver_polar"][:2].tolist(), ["0005", ""])

    def test_pressure_coordinate_must_be_exact(self):
        with Dataset(self.root / "level.nc", "w") as ds:
            archive.axis(ds, "level", "f8", [500., 850.], units="hPa")
            self.assertEqual(archive.pressure_axis(ds, Q), ("level", [500, 850]))
            ds["level"][0] = 500.5
            with self.assertRaises(ValueError):
                archive.pressure_axis(ds, Q)

    ACCEPTED = 56544
    LEVELS = [100, 200, 300, 400, 450, 500, 550, 600, 650, 700, 750,
              775, 800, 825, 850, 875, 900, 925, 950, 975, 1000]

    def cds_request(self, start, until, field_limit=ACCEPTED, **extra):
        variables = [dict(Q, id=name, code=name, band="" if name == "Z" else name) for name in "QRTUVWZD"]
        return dict(provider="cds", start=start, until=until, reserved=[], field_limit=field_limit,
                    selection=dict(variables=variables, hours=list(range(24)), levels=self.LEVELS), **extra)

    def cds_batches(self, req):
        """Plan to the end of the order, reserving each request like the coordinator."""
        batches, first, until = [], date.fromisoformat(req["start"]), date.fromisoformat(req["until"])
        while first < until:
            end = min(until, archive.next_month(first))
            batch = archive.plan(dict(req, start=first.isoformat(), end=end.isoformat()), self.root)
            if batch["start"] == end.isoformat():
                first = end
                continue
            batches.append(batch)
            self.assertLess(len(batches), 200)
            for var in batch["variables"]:
                req["reserved"].append(dict(start=batch["start"], end=batch["end"], variable=var["id"],
                                            hours=batch["hours"], levels=batch["levels"]))
        return batches

    def summary(self, batches):
        return [("".join(v["id"] for v in b["variables"]), len(b["levels"]), b["start"][5:], b["end"][5:])
                for b in batches]

    def assert_exact_cover(self, req, batches, limit):
        cells = set()
        for b in batches:
            a, z = map(date.fromisoformat, (b["start"], b["end"]))
            fields = {(v["id"], day, h, level) for v in b["variables"] for day in range(a.toordinal(), z.toordinal())
                      for h in b["hours"] for level in b["levels"]}
            self.assertLessEqual(len(fields), limit)
            self.assertTrue(cells.isdisjoint(fields))
            cells |= fields
            if z > archive.next_month(a):
                self.assertEqual((a.day, z.day), (1, 1))
                self.assertLessEqual(z, date(a.year + 1, 1, 1))
        days = (date.fromisoformat(req["until"]) - date.fromisoformat(req["start"])).days
        self.assertEqual(len(cells), days * 24 * (7 * 19 + 21))

    def test_cds_fewest_requests_for_the_remaining_orders(self):
        for start, until, count in (("2024-08-01", "2025-01-01", 11), ("2025-09-01", "2026-01-01", 9)):
            req = self.cds_request(start, until)
            batches = self.cds_batches(req)
            self.assertEqual(len(batches), count)
            self.assert_exact_cover(req, batches, self.ACCEPTED)
            whole = [b for b in self.summary(batches) if b[1] == 19]
            # Every month uses the same two groups, one request each.
            self.assertEqual({b[0] for b in whole}, {"QRTZ", "UVWD"})
            self.assertEqual([b for b in self.summary(batches) if b[1] != 19],
                             [("Z", 2, start[5:], until[5:])])

    def test_cds_requests_grow_with_the_accepted_size(self):
        for limit, count in ((42408, 15), (56544, 11), (60000, 11), (98951, 7), (98952, 6), (113088, 6)):
            req = self.cds_request("2024-08-01", "2025-01-01", field_limit=limit)
            batches = self.cds_batches(req)
            self.assertEqual(len(batches), count, (limit, self.summary(batches)))
            self.assert_exact_cover(req, batches, limit)

    def test_cds_single_month_keeps_geopotential_together(self):
        req = self.cds_request("2024-12-01", "2025-01-01")
        self.assertEqual({b[:2] for b in self.summary(self.cds_batches(req))},
                         {("QRT", 19), ("UVWD", 19), ("Z", 21)})

    def test_cds_multi_month_request_stops_at_held_fields(self):
        req = self.cds_request("2024-08-01", "2025-01-01")
        req["reserved"].append(dict(start="2024-11-10", end="2024-11-11", variable="Z", hours=[3], levels=[850]))
        batches = self.cds_batches(req)
        for b in batches:
            if b["levels"] == [500, 850] and b["start"] < "2024-11-01":
                self.assertLessEqual(b["end"], "2024-11-01")
        cells = [(v["id"], day, h, level) for b in batches for v in b["variables"]
                 for day in range(date.fromisoformat(b["start"]).toordinal(), date.fromisoformat(b["end"]).toordinal())
                 for h in b["hours"] for level in b["levels"]]
        self.assertEqual(len(cells), len(set(cells)))
        self.assertEqual(len(cells), 153 * 24 * 154 - 1)
        req = self.cds_request("2024-08-01", "2025-01-01")
        req["reserved"].append(dict(start="2024-09-01", end="2024-09-02", variable="Z", hours=[0], levels=[500],
                                    external=True))
        self.assertTrue(all(b["end"] == "2024-09-01" for b in [archive.plan(dict(req, end="2024-09-01"), self.root)]))

    def test_group_only_identical_gaps(self):
        req = self.cds_request("2024-01-01", "2024-02-01", end="2024-02-01", field_limit=120000)
        req["reserved"] = [dict(start="2024-01-10", end="2024-01-11", variable="R", hours=[0], levels=[100])]
        self.assertEqual([v["id"] for v in archive.plan(req, self.root)["variables"]], list("QTUVWD"))
        self.assertNotIn("variables", archive.plan(dict(req, provider="gee"), self.root))

    def test_cds_splits_days_only_when_one_variable_is_too_large(self):
        block = ([Q], 31, range(24), range(21))
        self.assertEqual(archive.cds_shape(block, date(2024, 1, 1), 1, 15624)[1:], (1, 31))
        self.assertEqual(archive.cds_shape(block, date(2024, 1, 1), 1, 8064), ((2, 2, 1), 1, 16))
        with self.assertRaises(ValueError):
            archive.cds_shape(block, date(2024, 1, 1), 1, 503)

    def test_grib_orientation_preserves_masks_and_column_order(self):
        source = self.field.astype(np.float64) / 7
        for rows, cols, start in [(False, False, 720), (True, True, 105), (False, True, 1439)]:
            expected = source[::-1] if rows else source
            order = (start + np.arange(1440) * (-1 if cols else 1)) % 1440
            actual = archive.orient_grib(source, rows, cols, start)
            np.testing.assert_array_equal(actual, expected[:, order].astype(np.float32))
            masked = np.ma.masked_equal(source, source[0, 100])
            actual = archive.orient_grib(masked, rows, cols, start)
            np.testing.assert_array_equal(actual.mask, (expected[:, order] == source[0, 100]))

    def test_grib_writer_optional_libraries(self):
        with patch("sys.platform", "linux"), patch.dict("sys.modules", {"h5py": None}):
            self.assertIsNone(archive.grib_chunk_writer())
        with patch("sys.platform", "linux"), patch.dict("sys.modules", {"h5py": object()}), \
                patch("ctypes.CDLL", side_effect=OSError("no libdeflate")):
            self.assertIsNone(archive.grib_chunk_writer())

    def test_grib_chunk_writer_matches_netcdf_increment(self):
        writer = archive.grib_chunk_writer()
        if writer is None:
            self.skipTest("optional GRIB compression libraries unavailable")
        previous = np.ma.masked_equal(self.field.copy(), self.field[200, 11])
        incoming = np.ma.array(-self.field, mask=False)
        incoming.mask[[1, 300, 720], 12] = True
        paths = []
        for name, backend in (("normal", None), ("direct", writer)):
            path = archive.daily_path(self.root / name, Q, DAY)
            paths.append(path)
            archive.merge_day(path, Q, DAY, {
                (DAY, 0, 500): (lambda: previous[archive.CENTRE], archive.GEE),
                (DAY, 1, 500): (lambda: previous, archive.GEE),
                (DAY, 2, 500): (lambda: previous[archive.CENTRE], archive.GEE),
            })
            fields = {(DAY, i, 500): (lambda: incoming.copy(), archive.CDS) for i in (0, 1, 3)}
            versions = {key: ("0005", "0005") for key in fields}
            self.assertEqual(archive.merge_day(path, Q, DAY, fields, versions, backend), 2)
        with Dataset(paths[0]) as normal, Dataset(paths[1]) as direct:
            for name in normal.variables:
                a, b = normal[name], direct[name]
                self.assertEqual(a.filters(), b.filters())
                self.assertEqual(a.chunking(), b.chunking())
                a.set_auto_mask(False)
                b.set_auto_mask(False)
                if name == "Q":
                    for hour in range(4):
                        self.assertTrue(a[hour, 1].tobytes() == b[hour, 1].tobytes())
                else:
                    np.testing.assert_array_equal(a[:], b[:])

    def test_compression_error_does_not_publish_partial_day(self):
        path = archive.daily_path(self.root, Q, DAY)
        self.put(Q, 2, 500, self.field, archive.GEE)
        before = path.stat()

        def fail(path, name, slabs):
            next(slabs)
            raise OSError("compression failed")

        with patch.object(archive, "publish_day") as publish, self.assertRaises(OSError):
            archive.merge_day(path, Q, DAY, {(DAY, 0, 500): (lambda: self.field, archive.CDS)}, write_chunks=fail)
        publish.assert_not_called()
        self.assertEqual(path.stat().st_ino, before.st_ino)
        self.assertEqual(archive.read_coverage(path, Q, DAY), {(2, 500)})
        self.assertFalse(list(path.parent.glob("*.part")))

    def test_parallel_days_preserve_concurrent_increments(self):
        from datetime import timedelta

        def write(job):
            day, hour = job
            path = archive.daily_path(self.root, Q, day)
            return archive.merge_day(path, Q, day, {(day, hour, 500): (lambda: self.field + hour, archive.CDS)})

        days = [DAY, DAY + timedelta(days=1)]
        jobs = [(day, hour) for day in days for hour in (0, 1)]
        self.assertEqual(archive.convert_days(write, jobs), 4)
        self.assertEqual(archive.convert_days(write, jobs), 0)
        for day in days:
            with Dataset(archive.daily_path(self.root, Q, day)) as ds:
                for h in range(2):
                    np.testing.assert_array_equal(ds["Q"][h, 1], self.field + h)
                    self.assertEqual(ds[archive.POLAR][h, 1], archive.CDS)

    def test_global_grib_increment(self):
        try:
            import eccodes as ec
        except ImportError:
            self.skipTest("ecCodes is needed for GRIB integration")
        file = self.root / "test.grib"
        self.put(Q, 0, 500, self.field[120:601], archive.GEE)
        with file.open("wb") as stream:
            for hour, short_name in ((1, "t"), (1, "q"), (0, "q"), (0, "t")):
                msg = ec.codes_grib_new_from_samples("regular_ll_pl_grib2")
                try:
                    for name, value in dict(Ni=1440, Nj=721, latitudeOfFirstGridPointInDegrees=90,
                                            longitudeOfFirstGridPointInDegrees=0, latitudeOfLastGridPointInDegrees=-90,
                                            longitudeOfLastGridPointInDegrees=359.75, iDirectionIncrementInDegrees=.25,
                                            jDirectionIncrementInDegrees=.25, dataDate=20240229, dataTime=hour * 100,
                                            level=500, shortName=short_name).items():
                        ec.codes_set(msg, name, value)
                    if short_name == "q" or hour:
                        ec.codes_set(msg, "setLocalDefinition", 1)
                        ec.codes_set_string(msg, "expver", "0005" if hour else "0001")
                    ec.codes_set_values(msg, np.full(721*1440, hour + (3.0 if short_name == "q" else 280.0)))
                    ec.codes_write(msg, stream)
                finally:
                    ec.codes_release(msg)
        temp = dict(Q, id="temperature", code="T", cf="T", upstream="t", units="K")
        request = dict(variable=Q, variables=[Q, temp], start=DAY.isoformat(), end="2024-03-01", hours=[0, 1], levels=[500],
                       file=str(file), grib=True)
        with self.assertRaises(ValueError):
            archive.merge_cds(dict(request, hours=[0, 1, 2]), self.root)
        self.assertFalse(archive.daily_path(self.root, temp, DAY).exists())
        self.assertEqual(archive.merge_cds(request, self.root)["written"], 4)
        with Dataset(archive.daily_path(self.root, temp, DAY)) as ds:
            self.assertEqual(ds["expver"].dimensions, ("time", "level"))
            self.assertEqual(ds["expver"][:2, 1].tolist(), ["", "0005"])
            np.testing.assert_array_equal(ds["T"][0, 1], 280)
            np.testing.assert_array_equal(ds["T"][1, 1], 281)
        self.assertEqual(archive.merge_cds(request, self.root)["written"], 0)
        with Dataset(archive.daily_path(self.root, Q, DAY)) as ds:
            self.assertEqual(ds["expver"][:2, 1].tolist(), ["", "0005"])
            self.assertEqual(ds["expver_polar"][:2, 1].tolist(), ["0001", "0005"])
            np.testing.assert_array_equal(ds["Q"][0, 1, 120:601], self.field[120:601])
            np.testing.assert_array_equal(ds["Q"][0, 1, :120], 3)
            np.testing.assert_array_equal(ds["Q"][1, 1], 4)


if __name__ == "__main__":
    unittest.main()
