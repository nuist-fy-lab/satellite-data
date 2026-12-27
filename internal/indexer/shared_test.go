package indexer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/archiveevent"
	"github.com/nuist-fy-lab/satellite-data/internal/archivepublish"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
	"github.com/nuist-fy-lab/satellite-data/internal/provider"
	"github.com/nuist-fy-lab/satellite-data/internal/provider/copernicus"
	"github.com/nuist-fy-lab/satellite-data/internal/state"
)

func TestSharedFilePermissionFailureIsNotReportedAsCorruptHeader(t *testing.T) {
	status, detail := sharedFileOpenError(fs.ErrPermission)
	if status != "error" || detail != "permission denied reading file header" {
		t.Fatalf("permission error was misidentified: %s, %s", status, detail)
	}
	status, detail = sharedFileOpenError(errors.New("other read error"))
	if status != "error" || detail != "cannot read file header" {
		t.Fatalf("unexpected read error: %s, %s", status, detail)
	}
}

func TestNativeJAXAFilenameUsesObservationDay(t *testing.T) {
	root := filepath.Join(t.TempDir(), "earthcare")
	name := "ECA_J_AUX__3D_AXS_20260620T2359_20260621T0010_11717D_vCc.h5"
	i := New(nil, nil, filepath.Dir(root), root)
	record := state.LocalFile{Filename: name, Path: filepath.Join(root, "AUX__3D", "20260620", name)}
	day, ok := i.earthCAREArchiveDay(record)
	if !ok || day.Distributor != "JAXA" || day.Day != "2026-06-20" || day.ProductType != "AUX__3D" {
		t.Fatalf("unexpected native JAXA archive day: %+v (%t)", day, ok)
	}
	record.Path = filepath.Join(root, "EarthCARE", "Auxiliary", "AUX", "AUX__3D", "2026", "06", "20", name)
	if actual, ok := i.earthCAREArchiveDay(record); !ok || actual != day {
		t.Fatalf("canonical archive day differs from legacy: %+v (%t)", actual, ok)
	}
	record.Path = filepath.Join(root, "EarthCARE", "JAXA", "Auxiliary", "AUX_3D", "vC", "2026", "06", "20", name)
	if actual, ok := i.earthCAREArchiveDay(record); !ok || actual != day {
		t.Fatalf("distributed archive day differs from legacy: %+v (%t)", actual, ok)
	}
	record.Path = filepath.Join(root, "EarthCARE", "JAXA", "Auxiliary", "AUX_3D", "vD", "2026", "06", "20", name)
	if _, ok := i.earthCAREArchiveDay(record); ok {
		t.Fatal("accepted an edition different from the native JAXA filename")
	}
	record.Path = filepath.Join(root, "EarthCARE", "Auxiliary", "AUX", "AUX__3D", "2026", "06", "21", name)
	if _, ok := i.earthCAREArchiveDay(record); ok {
		t.Fatal("accepted a native JAXA file under the wrong UTC day")
	}
}

func TestMAAPItemDirectorySuppliesObservationDayForCompanionAsset(t *testing.T) {
	root := filepath.Join(t.TempDir(), "earthcare")
	i := New(nil, nil, filepath.Dir(root), root)
	item := "ECA_JXCB_AC__CLP_2B_20250101T010203Z_20260101T010203Z_03863D"
	name := "companion.nc"
	record := state.LocalFile{Filename: name, Path: filepath.Join(root, "EarthCARE", "MAAP", "Synergy", "L2B", "AC__CLP_2B", "CB", "2025", "01", "01", item, name)}
	if day, ok := i.earthCAREArchiveDay(record); !ok || day.Distributor != "MAAP" || day.ProductType != "AC__CLP_2B" || day.Day != "2025-01-01" {
		t.Fatalf("unexpected MAAP item archive day: %+v (%t)", day, ok)
	}
	record.Path = filepath.Join(root, "EarthCARE", "MAAP", "Synergy", "L2B", "AC__CLP_2B", "CA", "2025", "01", "01", item, name)
	if _, ok := i.earthCAREArchiveDay(record); ok {
		t.Fatal("accepted a MAAP item under the wrong baseline")
	}
}

func TestHimawariHistoricalRootExcludesAuxiliaryFiles(t *testing.T) {
	base := t.TempDir()
	local := filepath.Join(base, "satellite")
	ahi := filepath.Join(local, "himawari", "Himawari-9", "AHI")
	hima := filepath.Join(ahi, "historical")
	if err := os.MkdirAll(ahi, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ahi, "managed.nc"), []byte("managed data"), 0o640); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"AHI_H09_CERES_V02_2km/202502/B13/202502010000.tir.01.fld.geoss.bz2",
		"AHI_H09_HSD_NOAA_S3/202502/01/0000/B13/HS_H09_20250201_0000_B13_FLDK_R20_S0110.DAT.bz2",
		"support/not-data.bz2", "manifests/not-data.bz2", "quarantine/not-data.bz2",
		"transfer_logs/not-data.bz2", "_partial_quarantine-old/not-data.bz2", ".rollback/not-data.bz2",
		"broken.bz2.part", "broken.bz2.part.corrupt.123", "old.tmp", "old.zip", "notes.txt",
	} {
		path := filepath.Join(hima, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("BZh9payload"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	idx := New(nil, store, local, "", "", hima)
	idx.scanLocal(t.Context())
	status, err := store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 3 || status.Unverified != 2 || status.Errors != 0 {
		t.Fatalf("historical Himawari payloads: %+v (%v)", status, err)
	}
	files, err := store.KnownLocalFilesBelow(t.Context(), hima)
	if err != nil || len(files) != 2 {
		t.Fatalf("payload inventory: %+v (%v)", files, err)
	}
	for _, file := range files {
		if file.Detail != "format header checked; no authoritative checksum" {
			t.Fatalf("historical payload was incorrectly verified: %+v", file)
		}
	}
	New(nil, store, local, "", "", filepath.Join(base, "missing")).scanLocal(t.Context())
	status, err = store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 3 {
		t.Fatalf("missing Himawari root dropped inventory: %+v (%v)", status, err)
	}
}

func TestSharedBzip2HeaderDoesNotProveCompletion(t *testing.T) {
	for _, content := range []string{"BZh1", "BZh9", "BZh0", "BZh:", "BZh", "xxxx", ""} {
		t.Run(content, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "payload.bz2")
			if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
				t.Fatal(err)
			}
			status, _ := checkSharedFile(path, int64(len(content)))
			want := "error"
			if content == "BZh1" || content == "BZh9" {
				want = "unverified"
			}
			if status != want {
				t.Fatalf("state=%s want=%s", status, want)
			}
		})
	}
}

type officialEarthCARE struct{ assets []model.Asset }

func (p officialEarthCARE) Source() model.Source                                    { return model.Source{ID: "earthcare"} }
func (p officialEarthCARE) Collections(context.Context) ([]model.Collection, error) { return nil, nil }
func (p officialEarthCARE) Search(_ context.Context, q model.Query) ([]model.Granule, error) {
	return []model.Granule{{ID: "earthcare:official-123", CollectionID: q.CollectionID,
		Start: q.Start.Add(time.Hour), End: q.End, Assets: p.assets}}, nil
}

func TestSharedRootsRequireChecksumForCompletion(t *testing.T) {
	base := t.TempDir()
	local := filepath.Join(base, "satellite")
	earth := filepath.Join(base, "EarthCare")
	era := filepath.Join(base, "ERA5")
	for _, root := range []string{local, earth, era} {
		if err := os.MkdirAll(root, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	h5 := []byte("\x89HDF\r\n\x1a\n" + "verified payload")
	name := "ECA_EXBC_CPR_FMR_2A_20260710T020939Z_20260710T040101Z_12014E.h5"
	path := filepath.Join(earth, "CPR_FMR_2A", "20260710", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, h5, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(era, "broken.nc"), []byte("not netcdf"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(era, "unknown"), []byte("unknown"), 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	assets := []model.Asset{{ID: "enclosure_h5", Name: name, Size: int64(len(h5)), URL: "https://example.test/" + name}}
	idx := New(provider.NewRegistry(officialEarthCARE{assets: assets}), store, local, earth, era)
	idx.scanLocal(t.Context())
	status, err := store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 3 || status.Verified != 0 || status.Unverified != 2 || status.Errors != 1 {
		t.Fatalf("unverified historical files: %+v (%v)", status, err)
	}
	invalid := archiveevent.Event{SourceID: "earthcare", CollectionID: "earthcare:official-collection:CPR_FMR_2A", GranuleID: "earthcare:official-123", ArchivePath: path, Filename: name, Size: int64(len(h5)), SHA256: hex.EncodeToString(make([]byte, 32))}
	if err := idx.RecordArchiveEvent(context.Background(), invalid); err == nil {
		t.Fatal("incorrect digest accepted")
	}
	valid := invalid
	digest := sha256.Sum256(h5)
	valid.SHA256 = hex.EncodeToString(digest[:])
	v := archivepublish.Version(path)
	adopted := valid
	adopted.Proof = &archivepublish.DigestProof{Version: v, SHA256: valid.SHA256}
	adopted.Proof.Version.CtimeNS++
	if err := idx.RecordArchiveEvent(t.Context(), adopted); err == nil {
		t.Fatal("accepted obsolete proof")
	}
	adopted.Proof.Version = v
	adopted.Proof.SHA256 = invalid.SHA256
	if err := idx.RecordArchiveEvent(t.Context(), adopted); err == nil {
		t.Fatal("accepted mismatched proof")
	}
	adopted.Proof.SHA256 = valid.SHA256
	adopted.AdoptedLocal, adopted.AssetID, adopted.ReferenceURL = true, assets[0].ID, assets[0].URL
	if err := idx.RecordArchiveEvent(t.Context(), adopted); err != nil {
		t.Fatal(err)
	}
	idx.scanLocal(t.Context())
	status, err = store.ArchiveScanStatus(t.Context())
	if err != nil || status.Verified != 0 || status.Unverified != 1 || status.Errors != 1 {
		t.Fatalf("local EarthCARE adoption must publish coverage without claiming official verification: %+v (%v)", status, err)
	}
	roundedMetadataSize := valid
	roundedMetadataSize.Size++
	if err := idx.RecordArchiveEvent(context.Background(), roundedMetadataSize); err != nil {
		t.Fatalf("matching SHA-256 and official asset identity should outweigh byte metadata: %v", err)
	}
	wrongOfficialItem := valid
	wrongOfficialItem.GranuleID = "earthcare:another-item"
	if err := idx.RecordArchiveEvent(context.Background(), wrongOfficialItem); err == nil {
		t.Fatal("file with wrong official item accepted")
	}
	if err := idx.RecordArchiveEvent(context.Background(), valid); err != nil {
		t.Fatal(err)
	}
	idx.scanLocal(t.Context())
	status, err = store.ArchiveScanStatus(t.Context())
	if err != nil || status.Verified != 1 || status.Unverified != 1 || status.Errors != 1 {
		t.Fatalf("verified archive was not indexed: %+v (%v)", status, err)
	}
	valid.ArchivePath = filepath.Join(t.TempDir(), "file.h5")
	if err := idx.RecordArchiveEvent(context.Background(), valid); err == nil {
		t.Fatal("path outside shared archive accepted")
	}
	outside := filepath.Join(base, "external")
	if err := os.Mkdir(outside, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(earth, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, name), h5, 0o640); err != nil {
		t.Fatal(err)
	}
	valid.ArchivePath = filepath.Join(earth, "alias", name)
	if err := idx.RecordArchiveEvent(context.Background(), valid); err == nil {
		t.Fatal("archive path escaped via symlink")
	}
}

func TestERA5ArchiveRequiresCDSResultManifest(t *testing.T) {
	base := t.TempDir()
	for _, dir := range []string{"satellite", "EarthCare", "ERA5/CDS/dataset/2024/01/01/job-1"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(base, "ERA5", "CDS", "dataset", "2024", "01", "01", "job-1", "file.nc")
	content := []byte("CDF\x02" + "generated result")
	if err := os.WriteFile(path, content, 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	idx := New(nil, store, filepath.Join(base, "satellite"), filepath.Join(base, "EarthCare"), filepath.Join(base, "ERA5"))
	digest := sha256.Sum256(content)
	event := archiveevent.Event{TaskID: 19, SourceID: "era5", CollectionID: "era5:dataset", GranuleID: "era5:job-1", Filename: "file.nc", ArchivePath: path, Size: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	if err := idx.RecordArchiveEvent(t.Context(), event); err == nil {
		t.Fatal("unmatched CDS result was accepted")
	}
	idx.scanLocal(t.Context())
	status, err := store.ArchiveScanStatus(t.Context())
	if err != nil || status.Verified != 0 || status.Unverified != 1 {
		t.Fatalf("unmatched CDS file: %+v (%v)", status, err)
	}
}

func TestCAMSZIPArchiveRetainsRequestProvenance(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	root := filepath.Join(base, "archive")
	filename := "result.zip"
	filepathInArchive := filepath.Join(root, "cams", "2020", "02", "job-1", filename)
	if err := os.MkdirAll(filepath.Dir(filepathInArchive), 0o750); err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	archive := zip.NewWriter(&payload)
	member, err := archive.Create("data.nc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write([]byte("CDF\x02" + "test NetCDF fixture")); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepathInArchive, payload.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const collection = "cams:" + copernicus.EAC4
	start := time.Date(2020, 2, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	selection := map[string]json.RawMessage{
		"variable": json.RawMessage(`["ozone"]`), "model_level": json.RawMessage(`["60"]`), "time": json.RawMessage(`["03:00"]`),
	}
	group, _, err := store.EnqueueDownloadGroup(ctx, "operator", start, end, []state.GroupProduct{{
		Source: "cams", Provider: "cams", Collection: collection, Inputs: selection,
	}})
	if err != nil {
		t.Fatal(err)
	}
	part := state.OnDemandPart{Start: start, End: end, JobID: "job-1",
		Submission: copernicus.Submission{CollectionID: collection, Inputs: selection}}
	if err := store.RecordOnDemandResult(ctx, group.Downloads[0].ID, 19, "job-1", collection, "cams:job-1", filename, int64(payload.Len()), part); err != nil {
		t.Fatal(err)
	}
	idx := New(nil, store, root)
	digest := sha256.Sum256(payload.Bytes())
	event := archiveevent.Event{TaskID: 19, SourceID: "cams", CollectionID: collection, GranuleID: "cams:job-1",
		Filename: filename, ArchivePath: filepathInArchive, Size: int64(payload.Len()), SHA256: hex.EncodeToString(digest[:])}
	if err := idx.RecordArchiveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	idx.scanLocal(ctx)
	inventory, err := store.OnDemandInventory(ctx, "")
	if err != nil || len(inventory.Files) != 1 {
		t.Fatalf("CAMS inventory: %+v (%v)", inventory, err)
	}
	file := inventory.Files[0]
	if !file.Verified || file.Dataset != collection || file.Start != "2020-02-01T00:00:00Z" || file.End != "2020-03-01T00:00:00Z" ||
		file.LevelType != "model" || len(file.Levels) != 1 || file.Levels[0] != "60" {
		t.Fatalf("missing verified CAMS request provenance: %+v", file)
	}
	legacy, err := store.ERA5Inventory(ctx)
	if err != nil || len(legacy.Files) != 0 {
		t.Fatalf("ERA5 inventory included CAMS: %+v (%v)", legacy, err)
	}
}

func TestMissingSharedArchiveRootDoesNotDropLocalIndex(t *testing.T) {
	base := t.TempDir()
	local := filepath.Join(base, "satellite")
	if err := os.MkdirAll(local, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "local.dat"), []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	New(nil, store, local).scanLocal(t.Context())
	status, err := store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 1 {
		t.Fatalf("initial index: %+v (%v)", status, err)
	}
	New(nil, store, local, filepath.Join(base, "missing-root")).scanLocal(t.Context())
	status, err = store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 1 {
		t.Fatalf("missing shared root erased old index: %+v (%v)", status, err)
	}
}

func TestHistoricalEarthCAREQueuesOnlyMatchingOfficialProductDay(t *testing.T) {
	base := t.TempDir()
	local := filepath.Join(base, "satellite")
	earth := filepath.Join(local, "earthcare")
	for _, root := range []string{local, earth} {
		if err := os.MkdirAll(root, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(earth, "CPR_FMR_2A", "20260710")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, filename := range []string{
		"ECA_EXBC_CPR_FMR_2A_20260710T020939Z_20260710T040101Z_12014E.h5",
		"ECA_EXBC_CPR_FMR_2A_20260709T020939Z_20260709T040101Z_12014E.h5",
	} {
		if err := os.WriteFile(filepath.Join(dir, filename), []byte("\x89HDF\r\n\x1a\ncontent"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	for _, filename := range []string{
		"ECA_EXBC_CPR_FMR_2A_20260711T020939Z_20260712T040101Z_12014E.h5",
		"ECA_EXBC_CPR_FMR_2A_20260611T020939Z_20260712T040101Z_12014E.h5",
	} {
		monthly := filepath.Join(earth, "CPR_FMR_2A", "2026", "07", filename)
		if err := os.MkdirAll(filepath.Dir(monthly), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(monthly, []byte("\x89HDF\r\n\x1a\ncontent"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	s, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	backup := filepath.Join(earth, "_excluded_versions", "CPR_FMR_2A", "20260710")
	if err := os.MkdirAll(backup, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backup, "ECA_EXBA_CPR_FMR_2A_20260710T020939Z_20260710T040101Z_12014E.h5"), []byte("\x89HDF\r\n\x1a\ncontent"), 0o640); err != nil {
		t.Fatal(err)
	}
	product := model.Product{ProductKey: "earthcare:EarthCAREL2Validated_MAAP:CPR_FMR_2A", SourceID: "earthcare", DataType: "CPR_FMR_2A"}
	if err := s.UpsertProducts(t.Context(), "earthcare", []model.Product{product}); err != nil {
		t.Fatal(err)
	}
	i := New(nil, s, local, earth)
	i.scanLocal(t.Context())
	status, err := s.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 4 {
		t.Fatalf("nested EarthCARE archive should index each primary file once: %+v (%v)", status, err)
	}
	batch, err := s.ClaimBatch(t.Context(), 7)
	if err != nil || batch.Product != product.ProductKey || len(batch.Days) != 2 || batch.Days[0] != "2026-07-10" || batch.Days[1] != "2026-07-11" {
		t.Fatalf("expected daily and monthly official EarthCARE lookups: %+v (%v)", batch, err)
	}
}

func TestUnreadableSharedDirectoryDoesNotRemainVerified(t *testing.T) {
	base := t.TempDir()
	local, earth := filepath.Join(base, "satellite"), filepath.Join(base, "EarthCare")
	for _, dir := range []string{local, earth} {
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	name := "ECA_EXBC_CPR_FMR_2A_20260710T020939Z_20260710T040101Z_12014E.h5"
	locked := filepath.Join(earth, "CPR_FMR_2A")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("\x89HDF\r\n\x1a\ncontent")
	file := filepath.Join(locked, name)
	if err := os.WriteFile(file, content, 0o640); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(base, "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	idx := New(nil, store, local, earth)
	idx.scanLocal(t.Context())
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("cannot simulate unreadable directory as current user")
	}
	idx.scanLocal(t.Context())
	status, err := store.ArchiveScanStatus(t.Context())
	if err != nil || status.Files != 1 || status.Unverified != 1 || status.Verified != 0 || len(status.SkippedPaths) != 1 {
		t.Fatalf("inaccessible archive should retain only unverified metadata: %+v (%v)", status, err)
	}
}

func TestEarthCAREScanOmitsPreviews(t *testing.T) {
	root := t.TempDir()
	i := New(nil, nil, filepath.Dir(root), root)
	for _, name := range []string{"a.HDR", "a.BID.JPEG", "b.jPg", "scene.h5"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	var warnings []string
	err := i.walkArchiveRoot(t.Context(), root, true, func(f state.ScannedLocalFile) error { seen = append(seen, f.Filename); return nil }, &warnings)
	if err != nil || len(seen) != 1 || seen[0] != "scene.h5" {
		t.Fatalf("files %v error %v", seen, err)
	}
}
