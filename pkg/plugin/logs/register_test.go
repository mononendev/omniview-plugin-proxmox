package logs

import (
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

// The SDK's manager admits the declared resources and kinds.
func TestPluginOptsAreAdmitted(t *testing.T) {
	opts := pluginOpts()
	if _, err := logsv2.NewManager(logsv2.ManagerConfig{
		Logger: logging.NewNop(), Resources: opts.Resources, Kinds: opts.Kinds,
	}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{keyNode, keyCephOSD, keyCephMon, keyCephMgr, keyCephMDS, keyTask} {
		if _, ok := opts.Resources[key]; !ok {
			t.Errorf("no log resource for %s", key)
		}
	}
}

func TestJournalSourceIsOpenableAndDefault(t *testing.T) {
	src := sourcesFor(keyCephOSD, "osd.19", body(map[string]any{"name": "osd.19", "host": "ares"}))
	if len(src) != 1 {
		t.Fatalf("sources = %+v", src)
	}
	got := src[0]
	if got.ID != "ares:ceph-osd@19" || got.Kind != kindJournal || !got.Default || got.Instance == "" ||
		got.Labels[labelNode] != "ares" || got.Labels[labelUnit] != "ceph-osd@19" {
		t.Errorf("source = %+v", got)
	}
	whole := sourcesFor(keyNode, "node/ares", body(map[string]any{"node": "ares"}))
	if len(whole) != 1 || whole[0].ID != "ares:syslog" {
		t.Errorf("node source = %+v", whole)
	}
}

func TestTaskSourceIsKeyedByUPID(t *testing.T) {
	src := taskSources(testUPID)
	if len(src) != 1 || src[0].ID != testUPID || src[0].Kind != kindTask || !src[0].Default || src[0].Instance != testUPID {
		t.Fatalf("source = %+v", src)
	}
}
