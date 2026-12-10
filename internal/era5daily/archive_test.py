"""Exercise batch planning and concurrent-safe incremental NetCDF writes."""
from datetime import date
from pathlib import Path
from tempfile import TemporaryDirectory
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
        self.field = np.arange(481 * 1440, dtype=np.float32).reshape(481, 1440)

    def put(self, var, hour, level, slab, source):
        path = archive.daily_path(self.root, var, DAY)
        return archive.merge_day(path, var, DAY, {(DAY, hour, level): (lambda: slab, source)})

    def plan(self, var, hours, levels, end="2024-03-01"):
        return archive.plan({"provider": "gee", "selection": {"variables": [var], "hours": hours, "levels": levels},
                             "start": DAY.isoformat(), "end": end}, self.root)

    def test_add_hour_and_preserve_earlier_values_on_duplicate(self):
        self.assertEqual(self.put(BLH, 12, 0, self.field, archive.GEE), 1)
        self.assertEqual(self.plan(BLH, [0, 12], [0])["hours"], [0])
        self.assertEqual(self.put(BLH, 12, 0, self.field + 100, archive.CDS), 0)
        missing = np.ma.masked_array(self.field.copy(), mask=np.zeros(self.field.shape, dtype=bool))
        missing.mask[0, 0] = True
        self.assertEqual(self.put(BLH, 0, 0, missing, archive.CDS), 1)
        path = archive.daily_path(self.root, BLH, DAY)
        with Dataset(path) as data:
            self.assertEqual(data["BLH"].shape, (24, 481, 1440))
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


if __name__ == "__main__":
    unittest.main()
