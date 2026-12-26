package transfer

import (
	"sync"

	"github.com/nuist-fy-lab/satellite-data/internal/dataplane/model"
	"golang.org/x/sys/unix"
)

// Keep proof of a completed readback in memory only. A ready-file JSON
// receipt alone cannot authorize skipping a file read after restart.
type fileVersion struct {
	dev, ino     uint64
	size         int64
	mtime, ctime unix.Timespec
}

func version(st *unix.Stat_t) fileVersion {
	return fileVersion{uint64(st.Dev), st.Ino, st.Size, st.Mtim, st.Ctim}
}

func readyVersion(path string) (fileVersion, bool) {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Mode&0022 != 0 {
		return fileVersion{}, false
	}
	return version(&st), true
}

type verifiedSegmentFile struct {
	taskID  int64
	version fileVersion
	digest  string
}

var readbacks = struct {
	sync.Mutex
	files map[string]verifiedSegmentFile
}{files: make(map[string]verifiedSegmentFile)}

func rememberReadback(path string, id int64, before fileVersion, digest string) {
	after, ok := readyVersion(path)
	// Rename changes ctime. All other identity fields must survive the move.
	before.ctime = after.ctime
	if !ok || before != after {
		return
	}
	readbacks.Lock()
	defer readbacks.Unlock()
	if len(readbacks.files) >= 128 {
		clear(readbacks.files)
	}
	readbacks.files[path] = verifiedSegmentFile{id, after, digest}
}

func takeReadback(task model.Task) (verifiedSegmentFile, bool) {
	if task.SourceID != "era5" && task.SourceID != "earthcare" {
		return verifiedSegmentFile{}, false
	}
	readbacks.Lock()
	proof, ok := readbacks.files[task.StagingPath]
	delete(readbacks.files, task.StagingPath)
	readbacks.Unlock()
	if !ok || proof.taskID != task.ID || task.Size != proof.version.size {
		return verifiedSegmentFile{}, false
	}
	current, ok := readyVersion(task.StagingPath)
	return proof, ok && current == proof.version
}
