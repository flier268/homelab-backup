package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/flier268/homelab-backup/internal/errs"
	"github.com/flier268/homelab-backup/internal/schedule"
	"github.com/flier268/homelab-backup/internal/web/auth"
)

// ScheduleEdit is the complete schedule of one backup.yaml. Empty
// strings leave a field out (retry_after then defaults to 30m and
// max_lateness to none).
type ScheduleEdit struct {
	Cron        string `json:"cron"`
	Enabled     bool   `json:"enabled"`
	RetryAfter  string `json:"retry_after"`
	MaxLateness string `json:"max_lateness"`
}

// render returns the "schedule:" block, two-space indented. Values are
// JSON strings, which YAML reads as double-quoted scalars.
func (e ScheduleEdit) render() string {
	var b strings.Builder
	b.WriteString("schedule:\n")
	field := func(key, value string) {
		if value != "" {
			quoted, _ := json.Marshal(value)
			b.WriteString("  " + key + ": " + string(quoted) + "\n")
		}
	}
	field("cron", e.Cron)
	if e.Enabled {
		b.WriteString("  enabled: true\n")
	} else {
		b.WriteString("  enabled: false\n")
	}
	field("retry_after", e.RetryAfter)
	field("max_lateness", e.MaxLateness)
	return b.String()
}

// replaceTopLevel replaces the top-level key's block in a YAML document
// with block (which ends in a newline), keeping every other line as it
// is, comments included. The block runs from the key's line to the line
// before the next top-level key; comment and blank lines at its end stay
// with what follows. A missing key is appended.
func replaceTopLevel(text, key, block string) (string, error) {
	loader, err := yaml.NewLoader(strings.NewReader(text))
	if err != nil {
		return "", errs.Invalidf("invalid YAML: %v", err)
	}
	var doc yaml.Node
	if err := loader.Load(&doc); err != nil && !errors.Is(err, io.EOF) {
		return "", errs.Invalidf("invalid YAML: %v", err)
	}
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return text + block, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return "", errs.Invalidf("the file is not a YAML mapping")
	}
	if root.Style&yaml.FlowStyle != 0 {
		return "", errs.Invalidf("the file is a flow-style mapping; edit it as text")
	}
	start := -1
	end := len(lines) // exclusive, 0-based
	for i := 0; i+1 < len(root.Content); i += 2 {
		k := root.Content[i]
		if start >= 0 {
			end = k.Line - 1
			break
		}
		if k.Kind == yaml.ScalarNode && k.Value == key {
			if k.Column != 1 {
				return "", errs.Invalidf("the top-level %s key is indented; edit it as text", key)
			}
			start = k.Line - 1
		}
	}
	if start < 0 {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return text + block, nil
	}
	// Comment and blank lines before the next key (its head comment)
	// stay with it.
	for end > start+1 && isBlankOrComment(lines[end-1]) {
		end--
	}
	if end > len(lines) {
		end = len(lines)
	}
	var out strings.Builder
	for _, l := range lines[:start] {
		out.WriteString(l)
	}
	out.WriteString(block)
	for _, l := range lines[end:] {
		out.WriteString(l)
	}
	return out.String(), nil
}

func isBlankOrComment(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

// handleScheduleEdit is PUT /api/manifest/schedule?dir=REL: replaces the
// schedule block of that backup.yaml and leaves the rest of the file,
// comments included, as it is. If-Match is the ETag of the file.
func (s *Server) handleScheduleEdit(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req ScheduleEdit
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"cron\", \"enabled\", \"retry_after\", \"max_lateness\"}")
		return
	}
	c, path, ok := s.manifestPath(w, r)
	if !ok {
		return
	}
	current, etag, err := readEditable(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if etag == absentETag {
		writeError(w, http.StatusNotFound, "no backup.yaml in this directory")
		return
	}
	if ifMatch(r) != etag {
		w.Header().Set("ETag", `"`+etag+`"`)
		writeError(w, http.StatusPreconditionFailed, "the file changed since it was loaded; reload it and apply your changes again")
		return
	}
	updated, err := replaceTopLevel(string(current), "schedule", req.render())
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, writeProblem{Error: "the schedule cannot be edited in place; nothing was written", Problems: []string{err.Error()}})
		return
	}
	// writeEditable checks If-Match again under its lock, so a change in
	// between is still a 412. Unlike a full backup.yaml write it does not
	// wait for the global lock: a running backup copies this file into the
	// snapshot's _meta, but the schedule block does not affect a restore.
	s.writeEditable(w, r, path, "schedule.write", false, []byte(updated), func(data []byte) error {
		_, err := s.validateManifestCandidate(c, path, data)
		return err
	})
}

type cronPreview struct {
	Cron string `json:"cron"`
}

// handleCronPreview is POST /api/schedule/preview: the next five runs of
// a cron expression in the server's time zone.
func (s *Server) handleCronPreview(w http.ResponseWriter, r *http.Request, _ string, _ auth.Session) {
	var req cronPreview
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"cron\": \"...\"}")
		return
	}
	spec, err := schedule.ParseCron(req.Cron, "cron")
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, writeProblem{Error: "invalid cron expression", Problems: []string{err.Error()}})
		return
	}
	zone := schedule.LocalTimezone()
	at := s.now().In(zone).Truncate(time.Minute).Add(time.Minute)
	runs := []time.Time{}
	for len(runs) < 5 {
		next, found, err := schedule.CronNext(spec, at)
		if err != nil || !found {
			break
		}
		runs = append(runs, next)
		at = next.Add(time.Minute)
	}
	// The browser shows the runs as the server's wall clock, the time the
	// cron expression is written in.
	local := make([]string, len(runs))
	for i, run := range runs {
		local[i] = run.In(zone).Format("2006-01-02 15:04 Mon")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cron":       spec,
		"timezone":   zoneLabel(schedule.LocalTimezoneName(), s.now().In(zone)),
		"next":       runs,
		"next_local": local,
	})
}

// zoneLabel describes the server's time zone: "Asia/Taipei (UTC+08:00)",
// or only the offset when the zone has no name.
func zoneLabel(name string, now time.Time) string {
	_, offset := now.Zone()
	sign := '+'
	if offset < 0 {
		sign, offset = '-', -offset
	}
	utc := fmt.Sprintf("UTC%c%02d:%02d", sign, offset/3600, offset%3600/60)
	if name == "" {
		return utc
	}
	return name + " (" + utc + ")"
}
