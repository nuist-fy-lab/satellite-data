package transfer

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
)

type ArchiveCheck struct {
	LookupSHA256 func(ctx context.Context, path string, mtimeNS int64) (string, error)
	OnProgress   func(int64)
}

// ReconcileArchive checks and hashes the existing publication in place.
// A recorded official proof provides stronger evidence when available.
func ReconcileArchive(ctx context.Context, task model.Task, archiveRoot string, check ArchiveCheck) (PromoteResult, error) {
	if err := ValidateTaskPaths(task.Name, task.RelativeDir); err != nil {
		return PromoteResult{}, err
	}
	if task.Size <= 0 || task.Size == math.MaxInt64 {
		return PromoteResult{}, &IntegrityError{Detail: "archive check requires an official file size"}
	}
	if _, err := httpsURL(task.URL); err != nil {
		return PromoteResult{}, err
	}
	root, err := os.OpenRoot(archiveRoot)
	if err != nil {
		return PromoteResult{}, err
	}
	defer root.Close()
	relative := filepath.Join(task.RelativeDir, task.Name)
	info, err := root.Lstat(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	if !info.Mode().IsRegular() || info.Size() != task.Size {
		return PromoteResult{}, &IntegrityError{Detail: "archive file type or size disagrees with the task"}
	}
	local, err := root.Open(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	defer local.Close()
	opened, err := local.Stat()
	if err != nil {
		return PromoteResult{}, err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() ||
		info.Size() != opened.Size() || !info.ModTime().Equal(opened.ModTime()) {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed before the check"}
	}

	path := filepath.Join(archiveRoot, relative)
	var knownSHA256 string
	if check.LookupSHA256 != nil {
		knownSHA256, err = check.LookupSHA256(ctx, path, info.ModTime().UnixNano())
		if err != nil {
			return PromoteResult{}, err
		}
	}
	if knownSHA256 == "" {
		if err := checkEarthCAREArchiveFormat(local, relative, info.Size()); err != nil {
			return PromoteResult{}, err
		}
	}
	digest := sha256.New()
	count, err := io.CopyBuffer(progressWriter{digest, func(n int64) {
		if check.OnProgress != nil && n > 0 {
			check.OnProgress(n)
		}
	}}, io.LimitReader(local, info.Size()+1), make([]byte, transferBufferSize))
	if err != nil {
		return PromoteResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return PromoteResult{}, err
	}
	if count != info.Size() {
		return PromoteResult{}, &IntegrityError{Detail: "archive size changed during the check"}
	}
	current, err := root.Lstat(relative)
	if err != nil {
		return PromoteResult{}, err
	}
	if !os.SameFile(info, current) || info.Size() != current.Size() || !info.ModTime().Equal(current.ModTime()) {
		return PromoteResult{}, &IntegrityError{Detail: "archive file changed during the check"}
	}
	sha := hex.EncodeToString(digest.Sum(nil))
	result := PromoteResult{Path: path, Size: info.Size(), SHA256: sha, OfficialStatus: model.ArchiveAdoptedLocal}
	if knownSHA256 == "" {
		return result, nil
	}
	if sha != knownSHA256 {
		return PromoteResult{}, &IntegrityError{Detail: "local archive SHA-256 differs from the verified index"}
	}
	result.OfficialStatus, result.OfficialAlgorithm, result.OfficialValue = "verified", "SHA256", sha
	return result, nil
}

func checkEarthCAREArchiveFormat(file *os.File, name string, size int64) error {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".h5", ".hdf5", ".nc":
		return checkHDF5Archive(file, size)
	case ".hdr", ".eof", ".xml":
		var document struct{ XMLName xml.Name }
		if err := xml.NewDecoder(io.NewSectionReader(file, 0, size)).Decode(&document); err != nil {
			return &IntegrityError{Detail: "invalid EarthCARE XML header"}
		}
	case ".zip":
		if bundle, err := zip.NewReader(file, size); err != nil || len(bundle.File) == 0 {
			return &IntegrityError{Detail: "invalid EarthCARE ZIP directory"}
		}
	default:
		return &IntegrityError{Detail: "EarthCARE archive format requires review"}
	}
	return nil
}

func checkHDF5Archive(file io.ReaderAt, size int64) error {
	var header [24]byte
	if _, err := file.ReadAt(header[:], 0); err != nil || string(header[:8]) != "\x89HDF\r\n\x1a\n" {
		return &IntegrityError{Detail: "invalid EarthCARE HDF5 signature"}
	}
	// The first three addresses are base, free-space or extension, and EOF.
	version := header[8]
	var offsetSize, addressStart int
	switch version {
	case 0, 1:
		offsetSize, addressStart = int(header[13]), 24+4*int(version)
	case 2, 3:
		offsetSize, addressStart = int(header[9]), 12
	default:
		return &IntegrityError{Detail: "unsupported EarthCARE HDF5 superblock version"}
	}
	if offsetSize != 2 && offsetSize != 4 && offsetSize != 8 {
		return &IntegrityError{Detail: "invalid EarthCARE HDF5 address size"}
	}
	var eof [8]byte
	if _, err := file.ReadAt(eof[:offsetSize], int64(addressStart+2*offsetSize)); err != nil || binary.LittleEndian.Uint64(eof[:]) != uint64(size) {
		return &IntegrityError{Detail: "EarthCARE HDF5 end-of-file address differs from the archive size"}
	}
	return nil
}
