package web

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/manifest"
	"github.com/flier268/homelab-backup/internal/runner"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// snapshotTimeout bounds one restic snapshots run.
const snapshotTimeout = 60 * time.Second

// Snapshot is one restic snapshot of this host.
type Snapshot struct {
	ID       string   `json:"id"`
	ShortID  string   `json:"short_id"`
	Time     string   `json:"time"`
	Hostname string   `json:"hostname"`
	Paths    []string `json:"paths"`
	Tags     []string `json:"tags"`
	Service  *string  `json:"service"`
	// ManifestMissing is true when the snapshot's service has no backup.yaml
	// below services_root (lost, or a new host during disaster recovery),
	// false when it has one, and null for a snapshot without a service tag
	// or when services_root could not be read.
	ManifestMissing *bool `json:"manifest_missing"`
}

// handleSnapshots lists this host's snapshots, optionally of one service.
// restic runs without the global lock (--no-lock), so the list works
// while a backup runs; one listing at a time. Every snapshot is listed,
// also those of services without a local backup.yaml, which are marked
// (manifest_missing) so that they can be found and restored.
func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	service := r.URL.Query().Get("service")
	if service != "" && !manifest.ValidServiceName(service) {
		writeError(w, http.StatusBadRequest, "invalid service name")
		return
	}
	if !s.snapshotsBusy.TryLock() {
		writeError(w, http.StatusConflict, "a snapshot listing is already running")
		return
	}
	defer s.snapshotsBusy.Unlock()
	c, err := s.loadConfig()
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "the configuration cannot be loaded: ", err)
		return
	}
	env, err := s.resticEnv(c)
	if err != nil {
		writeErrorFrom(w, http.StatusServiceUnavailable, "", err)
		return
	}
	argv := []string{"restic", "snapshots", "--json", "--no-lock", "--host", str(c["host_id"])}
	if service != "" {
		argv = append(argv, "--tag", "service:"+service)
	}
	res, err := s.run(argv, runner.Options{Env: env, Capture: true, NoCheck: true, Quiet: true, Timeout: snapshotTimeout})
	switch {
	case errs.Is(err, errs.TimedOut):
		writeError(w, http.StatusGatewayTimeout, "restic snapshots did not finish within 60 seconds")
		return
	case err != nil:
		writeErrorFrom(w, http.StatusBadGateway, "restic snapshots: ", err)
		return
	case res.ReturnCode != 0:
		writeError(w, http.StatusBadGateway, "restic snapshots failed: "+lastLines(res.Stderr, 3))
		return
	}
	snapshots, err := parseSnapshots(res.Stdout)
	if err != nil {
		writeErrorFrom(w, http.StatusBadGateway, "", err)
		return
	}
	// The list does not depend on services_root: a problem there only
	// leaves manifest_missing unknown.
	var manifestError *string
	if local, err := s.localServices(c); err != nil {
		manifestError = ptr(err.Error())
	} else {
		markMissingManifests(snapshots, local)
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snapshots, "manifest_error": manifestError})
}

// markMissingManifests sets ManifestMissing on every snapshot with a
// service tag: whether local, the services with a backup.yaml, lacks it.
func markMissingManifests(snapshots []Snapshot, local map[string]bool) {
	for i := range snapshots {
		if svc := snapshots[i].Service; svc != nil {
			snapshots[i].ManifestMissing = ptr(!local[*svc])
		}
	}
}

// parseSnapshots decodes restic's JSON, newest first.
func parseSnapshots(stdout string) ([]Snapshot, error) {
	var raw []struct {
		ID       string   `json:"id"`
		ShortID  string   `json:"short_id"`
		Time     string   `json:"time"`
		Hostname string   `json:"hostname"`
		Paths    []string `json:"paths"`
		Tags     []string `json:"tags"`
	}
	if strings.TrimSpace(stdout) == "" {
		stdout = "[]"
	}
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		return nil, errs.Failedf("invalid JSON from restic snapshots: %v", err)
	}
	out := make([]Snapshot, 0, len(raw))
	for _, r := range raw {
		snap := Snapshot{ID: r.ID, ShortID: r.ShortID, Time: r.Time, Hostname: r.Hostname, Paths: r.Paths, Tags: r.Tags}
		if snap.ShortID == "" && len(r.ID) >= 8 {
			snap.ShortID = r.ID[:8]
		}
		if snap.Paths == nil {
			snap.Paths = []string{}
		}
		if snap.Tags == nil {
			snap.Tags = []string{}
		}
		for _, tag := range r.Tags {
			if name, ok := strings.CutPrefix(tag, "service:"); ok {
				snap.Service = ptr(name)
				break
			}
		}
		out = append(out, snap)
	}
	at := func(s Snapshot) time.Time { t, _ := time.Parse(time.RFC3339Nano, s.Time); return t }
	sort.SliceStable(out, func(i, j int) bool { return at(out[i]).After(at(out[j])) })
	return out, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}
