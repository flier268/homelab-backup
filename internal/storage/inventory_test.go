package storage

import (
	"encoding/json"
	"testing"

	"github.com/flier268/homelab-backup/internal/inventory"
)

// The entries must load as inventory models and serialise like the
// _meta/inventory.json blocks of parity/golden/backup-external-volumes.txt
// and backup-live-mode-writers.txt.
func TestEntriesLoadAsInventoryModels(t *testing.T) {
	named, dbdata, gone := "shared_named", "dbdata", "gone_volume"
	document := map[string]any{
		"version": 1, "service": "demo",
		"paths": []PathEntry{
			{ID: "tree", Path: "/srv/parity/data/demo", Type: "directory", Present: true,
				CaptureMethod: "best-effort", Writers: []string{"aaa111"},
				Ancestors: []Ancestor{{Path: "srv", UID: 0, GID: 0, Mode: 0o755}}},
			{ID: "opt", Path: "missing", Present: false, CaptureMethod: "quiesced-copy"},
		},
		"volumes": []VolumeEntry{
			{ID: "db", ComposeVolume: &dbdata, ActualName: "webproj_dbdata", Present: true,
				CaptureMethod: "best-effort", Writers: []string{"bbb222"}},
			{ID: "gone", Name: &gone, ActualName: gone, Present: false, CaptureMethod: "quiesced-copy"},
		},
		"compose": ComposeIdentity{
			ProjectName: "webproj", Services: []string{"app", "db"}, ComposeFiles: []string{"compose.yaml"},
			Volumes: []ComposeVolumeIdentity{{ID: "db", LogicalName: &dbdata, ActualName: "webproj_dbdata"},
				{ID: "named", ActualName: named}},
		},
	}
	model, err := inventory.FromSnapshotData(document)
	must(t, err)
	got, err := json.Marshal(model)
	must(t, err)
	want := `{"version":1,"service":"demo","paths":[` +
		`{"id":"tree","path":"/srv/parity/data/demo","type":"directory","present":true,` +
		`"ancestors":[{"path":"srv","uid":0,"gid":0,"mode":493}],"capture_method":"best-effort","writers":["aaa111"]},` +
		`{"id":"opt","path":"missing","present":false,"capture_method":"quiesced-copy"}],` +
		`"volumes":[{"id":"db","compose_volume":"dbdata","actual_name":"webproj_dbdata","present":true,` +
		`"capture_method":"best-effort","writers":["bbb222"]},` +
		`{"id":"gone","name":"gone_volume","actual_name":"gone_volume","present":false,"capture_method":"quiesced-copy"}],` +
		`"compose":{"project_name":"webproj","compose_files":["compose.yaml"],"services":["app","db"],` +
		`"volumes":[{"id":"db","logical_name":"dbdata","actual_name":"webproj_dbdata"},` +
		`{"id":"named","actual_name":"shared_named"}]}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// Unset names are written as explicit nulls, as in inventories from
	// earlier releases.
	raw, _ := json.Marshal(VolumeEntry{ID: "x", ActualName: "x"})
	if string(raw) != `{"id":"x","name":null,"compose_volume":null,"actual_name":"x","present":false,"capture_method":""}` {
		t.Fatal(string(raw))
	}
}
