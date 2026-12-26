package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
	"github.com/nuist-fy-lab/satellite-data/internal/model"
)

func TestMAAPAudit(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	checkMAAPAudit(t, s)
}

func checkMAAPAudit(t *testing.T, s *Store) {
	ctx := t.Context()
	root := t.TempDir()
	const item = "ECA_JXBB_AC__CLP_2B_20251025T173202Z_20251027T094617Z_08010A"
	const name = item + ".h5"
	const key = "earthcare:EarthCAREL2Validated_MAAP:AC__CLP_2B"
	const alias = "earthcare:EarthCAREL2InstChecked_MAAP:AC__CLP_2B"
	at := time.Date(2025, 10, 25, 17, 32, 2, 0, time.UTC)
	dir, _ := earthcarearchive.MAAPDirectory(item, "AC__CLP_2B", at)
	path := filepath.Join(root, dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}, {ProductKey: alias, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	scan := func() {
		t.Helper()
		_, err := s.ReplaceLocalFileScan(ctx, []string{root}, func(add func(ScannedLocalFile) error) ([]string, error) {
			return nil, add(ScannedLocalFile{LocalFile: LocalFile{SourceID: "earthcare", Path: path, Filename: name, Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), State: "unverified"}, CheckVerification: true})
		}, func(LocalFile) {})
		if err != nil {
			t.Fatal(err)
		}
	}
	scan()
	sibling := strings.Replace(path, "/MAAP/", "/MAAP-old/", 1)
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_files(path,filename,size,mtime_ns,state,updated_at)
		VALUES(?,?,?,?,'unverified','')`, sibling, name, info.Size(), info.ModTime().UnixNano()); err != nil {
		t.Fatal(err)
	}
	known, err := s.KnownLocalFilesBelow(ctx, filepath.Join(root, "EarthCARE", "MAAP"))
	if err != nil || len(known) != 1 || known[0].Path != path {
		t.Fatalf("MAAP directory lookup: %+v, %v", known, err)
	}
	save := func(k, url string, n int64) {
		t.Helper()
		g := model.Granule{ID: "earthcare:" + item, Start: at, Assets: []model.Asset{{Name: name, URL: url, Size: n}}}
		if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: k, Days: []string{"2025-10-25"}}, []model.Granule{g}); err != nil {
			t.Fatal(err)
		}
	}
	page := func(count int) earthcarearchive.AuditPage {
		t.Helper()
		p, err := s.MAAPAuditPage(ctx, root, "")
		if err != nil || len(p.Files) != count {
			t.Fatalf("want %d files: %+v %v", count, p, err)
		}
		return p
	}
	if next := page(0).Next; next != path {
		t.Fatalf("unmatched file cursor = %q, want %q", next, path)
	}
	if next, err := s.MAAPAuditPage(ctx, root, path); err != nil || next.Next != "" || len(next.Files) != 0 {
		t.Fatalf("cursor repeated or escaped MAAP directory: %+v, %v", next, err)
	}
	const url = "https://example.test/" + name
	save(key, url, 0)
	page(0)
	save(key, url, info.Size())
	save(alias, url, info.Size()+1)
	page(0)
	save(alias, url+"?other", info.Size())
	page(0)
	save(alias, url, info.Size())
	f := page(1).Files[0]
	f.SHA256 = strings.Repeat("ab", 32)
	record := func(file earthcarearchive.AuditFile, want bool) {
		t.Helper()
		if ok, err := s.RecordMAAPAudit(ctx, root, file); err != nil || ok != want {
			t.Fatalf("accepted=%v want=%v err=%v", ok, want, err)
		}
	}
	bad := f
	bad.MtimeNS++
	record(bad, false)
	bad = f
	bad.Path = filepath.Join(root, "..", name)
	record(bad, false)
	bad = f
	bad.SHA256 = strings.Repeat("z", 64)
	record(bad, false)
	save(alias, url+"?other", info.Size())
	record(f, false)
	save(alias, url, info.Size())
	record(f, true)
	record(f, false)
	page(0)
	scan()
	var detail string
	if err := s.db.QueryRowContext(ctx, `SELECT detail FROM local_files WHERE path=?`, path).Scan(&detail); err != nil || detail != "sha256_local:"+f.SHA256 {
		t.Fatalf("local proof: %q %v", detail, err)
	}
	rev, err := s.ArchivedEarthCARERevisions(ctx)
	if err != nil || strings.Join(rev[key]["2025"], "") != "BB" || strings.Join(rev[alias]["2025"], "") != "BB" {
		t.Fatalf("missing MAAP aliases: %v %v", rev, err)
	}
	var proofs int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM verified_archive_files WHERE path=?`, path).Scan(&proofs); err != nil || proofs != 0 {
		t.Fatalf("unexpected official proof: %d %v", proofs, err)
	}
}

func TestJAXAStandardAudit(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	root := t.TempDir()
	const key = "earthcare:GPortal:AC__CLP_2B"
	const name = "ECA_J_AC__CLP_2BS_20250201T0544_20250201T0556_03863D_vCb.h5"
	const item = "earthcare:gportal:ECA_J_AC__CLP_2BS_20250201T0544_20250201T0556_03863D_vCb"
	const dir = "CPR+ATLID/2B.AC_CLP/vC/2025/02/01"
	const location = "sftp://sftp.gportal.jaxa.jp/product/Standard/EarthCARE/" + dir + "/" + name
	file := filepath.Join(root, "EarthCARE/JAXA", dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProducts(ctx, "earthcare", []model.Product{{ProductKey: key, SourceID: "earthcare"}}); err != nil {
		t.Fatal(err)
	}
	g := model.Granule{ID: item, Start: time.Date(2025, 2, 1, 5, 44, 0, 0, time.UTC), Assets: []model.Asset{{Name: name, URL: location, Size: info.Size()}}}
	if err := s.SaveOfficialBatch(ctx, WorkBatch{Product: key, Days: []string{"2025-02-01"}}, []model.Granule{g}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, filepath.Join(root, "AC_CLP/vC/2025/02/01", name), strings.Replace(file, "/vC/", "/vD/", 1)} {
		if _, err := s.writer.ExecContext(ctx, `INSERT INTO local_files(path,filename,size,mtime_ns,state,updated_at) VALUES(?,?,?,?,'unverified','')`, path, name, info.Size(), info.ModTime().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.EarthCAREAuditPage(ctx, root, "")
	if err != nil || len(page.Files) != 1 || page.Files[0].Path != file {
		t.Fatalf("page %+v: %v", page, err)
	}
	f := page.Files[0]
	f.SHA256 = strings.Repeat("ab", 32)
	if ok, err := s.RecordMAAPAudit(ctx, root, f); !ok || err != nil {
		t.Fatalf("receipt %v %v", ok, err)
	}
	var got string
	if err := s.db.QueryRowContext(ctx, "SELECT official_item FROM earthcare_local_archive_files WHERE path=?", file).Scan(&got); err != nil || got != item {
		t.Fatalf("identity %q %v", got, err)
	}
	if page, err = s.EarthCAREAuditPage(ctx, root, ""); err != nil || len(page.Files) != 0 {
		t.Fatalf("duplicate %+v %v", page, err)
	}
}
