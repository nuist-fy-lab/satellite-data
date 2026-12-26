package archivepublish

import (
	"context"
	"encoding/hex"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// FileVersion travels only over the private archive socket. In particular,
// matching size and mtime alone do not authorize reuse of a digest.
type FileVersion struct {
	Device, Inode          uint64
	Size, MtimeNS, CtimeNS int64
}

func identity(st *unix.Stat_t) FileVersion {
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return FileVersion{}
	}
	return FileVersion{uint64(st.Dev), st.Ino, st.Size, st.Mtim.Nano(), st.Ctim.Nano()}
}

func Version(path string) FileVersion {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return FileVersion{}
	}
	return identity(&st)
}

func OpenVersion(f *os.File) FileVersion {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return FileVersion{}
	}
	return identity(&st)
}

func (v FileVersion) Matches(path string) bool {
	return v.Inode != 0 && v == Version(path)
}

// Bound memory if the control plane is offline. Missing proofs fall back to
// verification. Never create a proof from the path at notification time.
var digests = struct {
	sync.Mutex
	entries map[FileVersion]string
	keys    [4096]FileVersion
	next    int
}{entries: make(map[FileVersion]string)}

func (v FileVersion) Remember(digest string) {
	if v.Inode == 0 || len(digest) != 64 {
		return
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return
	}
	digests.Lock()
	defer digests.Unlock()
	if _, exists := digests.entries[v]; !exists {
		delete(digests.entries, digests.keys[digests.next])
		digests.keys[digests.next] = v
		digests.next = (digests.next + 1) % len(digests.keys)
	}
	digests.entries[v] = digest
}

func (v FileVersion) Digest() string {
	digests.Lock()
	defer digests.Unlock()
	return digests.entries[v]
}

// Publishing changes ctime through rename, permissions or link count.
func (v FileVersion) Published(path, digest string) {
	if v.Inode == 0 {
		return
	}
	current := Version(path)
	v.CtimeNS = current.CtimeNS
	if v == current {
		current.Remember(digest)
	}
}

// DigestProof is used only between the trusted local services. The sender
// must have observed these bytes, independently of any catalogue checksum.
type DigestProof struct {
	Version FileVersion
	SHA256  string
}

func LocalProof(path string) *DigestProof {
	v := Version(path)
	if sum := v.Digest(); sum != "" {
		return &DigestProof{v, sum}
	}
	return nil
}

// Serialize cold reads of the same file within a process. A waiter can
// retry if the reader fails or is cancelled before publishing its digest.
var reading sync.Map

func (v FileVersion) BeginRead(ctx context.Context) (func(), error) {
	if v.Inode == 0 {
		return func() {}, nil
	}
	done := make(chan struct{})
	for {
		active, loaded := reading.LoadOrStore(v, done)
		if !loaded {
			return func() { reading.Delete(v); close(done) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-active.(chan struct{}):
		}
	}
}
