package broker

import (
	"io/fs"
	"testing"
)

// The broker this build embeds, if any, fits this plugin: its version is the
// module version go.mod pins and it speaks the client's wire version.
func TestTheEmbeddedBrokerFitsThisPlugin(t *testing.T) {
	if _, err := fs.Stat(embedded, "embedded/manifest.json"); err != nil {
		t.Skip("not bundled: run make broker")
	}
	if err := Source.Bundled(); err != nil {
		t.Fatal(err)
	}
}
