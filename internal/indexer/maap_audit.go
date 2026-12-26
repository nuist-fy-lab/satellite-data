package indexer

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/nuist-fy-lab/satellite-data/internal/earthcarearchive"
)

// MAAPAudit is served exclusively on the private archive event socket.
func (i *Indexer) MAAPAudit(w http.ResponseWriter, r *http.Request) {
	root := i.sharedRoots[0]
	switch r.Method {
	case http.MethodGet:
		readPage := i.store.MAAPAuditPage
		if r.URL.Query().Get("jaxa") == "1" {
			readPage = i.store.EarthCAREAuditPage
		}
		page, err := readPage(r.Context(), root, r.URL.Query().Get("after"))
		if err == nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(page)
			return
		}
		slog.Warn("MAAP inventory lookup failed", "error", err)
	case http.MethodPost:
		var f earthcarearchive.AuditFile
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&f); err != nil {
			http.Error(w, "invalid audit", http.StatusBadRequest)
			return
		}
		if f.Proof != nil && (f.Proof.SHA256 != f.SHA256 || !f.Proof.Version.Matches(f.Path)) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		ok, err := i.store.RecordMAAPAudit(r.Context(), root, f)
		if err == nil {
			if !ok {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if f.Proof != nil {
				f.Proof.Version.Remember(f.SHA256)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		slog.Warn("MAAP local audit write failed", "error", err)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
}
