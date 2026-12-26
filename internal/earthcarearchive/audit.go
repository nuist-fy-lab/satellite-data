package earthcarearchive

import "github.com/nuist-fy-lab/satellite-data/internal/archivepublish"

// AuditFile identifies an existing file, never a download or an official checksum.
// Asset binds a local read to a catalogue URL without disclosing that URL.
type AuditFile struct {
	Proof         *archivepublish.DigestProof `json:",omitempty"`
	Path          string
	Size, MtimeNS int64
	Asset         string
	SHA256        string `json:",omitempty"`
}

type AuditPage struct {
	Root  string
	Files []AuditFile
	Next  string
}
