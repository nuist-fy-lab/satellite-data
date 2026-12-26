package earthcarearchive

// AuditFile identifies an existing file, never a download or an official checksum.
// Asset binds a local read to a catalogue URL without disclosing that URL.
type AuditFile struct {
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
