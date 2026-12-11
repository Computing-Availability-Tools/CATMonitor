package exporter

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
)

// componentPattern bounds /snapshot/{component} path segments to plain
// lowercase identifiers so the route can never traverse outside snapshotDir.
var componentPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// registerSnapshotRoutes adds read-only passthrough routes for the global and
// per-component snapshot files the daemon writes atomically into snapshotDir:
//
//	GET /snapshot              -> snapshot.json         (GlobalSnapshot)
//	GET /snapshot/{component}  -> snapshot_<component>.json (CompSnapshot)
//
// The handlers only read files the daemon already produced (WriteJSONAtomic
// guarantees a complete file), so serving them is lock-free and stateless and
// never touches the collection pipeline. A missing snapshot (not enabled yet
// or first write still pending) yields 404; an invalid component yields 400.
func registerSnapshotRoutes(mux *http.ServeMux, dir string) {
	serveFile := func(w http.ResponseWriter, path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			http.Error(w, `{"error":"snapshot not ready"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(data)
	}

	mux.HandleFunc("GET /snapshot", func(w http.ResponseWriter, r *http.Request) {
		serveFile(w, filepath.Join(dir, "snapshot.json"))
	})
	mux.HandleFunc("GET /snapshot/{component}", func(w http.ResponseWriter, r *http.Request) {
		component := r.PathValue("component")
		if !componentPattern.MatchString(component) {
			http.Error(w, `{"error":"invalid component"}`, http.StatusBadRequest)
			return
		}
		serveFile(w, filepath.Join(dir, "snapshot_"+component+".json"))
	})
}
