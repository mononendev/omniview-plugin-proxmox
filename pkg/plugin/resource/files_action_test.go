package resource

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

const goodCluster = "clusters:\n  - id: east\n    url: https://pve1.example:8006\n    token_id: a@pve!b\n    token_secret: s3cr3t-value\n"

func filesOf(t *testing.T, texts ...string) []map[string]any {
	t.Helper()
	dir := t.TempDir()
	files := make([]string, len(texts))
	for i, text := range texts {
		files[i] = filepath.Join(dir, string(rune('a'+i))+".yaml")
		if text == "" {
			continue
		}
		if err := os.WriteFile(files[i], []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := newProvider(func() ([]string, error) { return files, nil })
	if err != nil {
		t.Fatal(err)
	}
	input, err := resourcev2.ValueFromNative(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is connected: the page asks when no cluster could be loaded.
	value, err := p.Action(t.Context(), resourcev2.ActionRequest{Action: actionClusterFiles, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	native, err := resourcev2.NativeFromValue(value)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, item := range native.(map[string]any)["files"].([]any) {
		out = append(out, item.(map[string]any))
	}
	return out
}

func TestTheClustersPageLearnsWhyAFileWasNotLoaded(t *testing.T) {
	for name, tc := range map[string]struct {
		text, state, reason string
		newer               bool
	}{
		"read":               {goodCluster, "read", "", false},
		"missing":            {"", "missing", "", false},
		"a later key":        {goodCluster + "    teleport: {a: 1}\n", "failed", `line 6: unknown key "teleport"`, true},
		"not YAML":           {goodCluster + "  bad\n", "failed", "line", false},
		"a wrong type":       {goodCluster + "    insecure_skip_verify: s3cr3t-value\n", "failed", "line 6: a value of the wrong type", false},
		"a secret as a key":  {goodCluster + "    s3cr3t-value: x\n", "failed", "line 6: unknown key", true},
		"a secret as alias":  {"clusters:\n  - id: east\n    token_secret: *s3cr3t-value\n", "failed", "must be in quotes", false},
		"a login in a URL":   {strings.Replace(goodCluster, "https://", "https://u:s3cr3t-value@", 1), "failed", "must not include credentials", false},
		"a token as user":    {strings.Replace(goodCluster, "https://", "https://s3cr3t-value@", 1), "failed", "must not include credentials", false},
		"a token in query":   {strings.Replace(goodCluster, ":8006", ":8006/x?token=s3cr3t-value", 1), "failed", "must not include", false},
		"a secret as path":   {strings.Replace(goodCluster, ":8006", ":8006/s3cr3t-value", 1), "failed", "must not include a path", false},
		"a secret scheme":    {strings.Replace(goodCluster, "https://pve1.example:8006", "s3cr3t-value:x", 1), "failed", "must use https", false},
		"a key of two words": {goodCluster + "    token secret: x\n", "failed", "line 6: unknown key", true},
		"a broken URL":       {strings.Replace(goodCluster, "https://pve1.example:8006", "'https://u:s3cr3t-value@%zz'", 1), "failed", "invalid url", false},
	} {
		t.Run(name, func(t *testing.T) {
			got := filesOf(t, tc.text)[0]
			if got["state"] != tc.state || !strings.Contains(got["reason"].(string), tc.reason) || got["newer"] != tc.newer {
				t.Fatalf("%v", got)
			}
			if strings.Contains(got["reason"].(string), "s3cr3t") {
				t.Fatalf("the reason holds a value of the file: %v", got["reason"])
			}
			if strings.Contains(got["reason"].(string), got["file"].(string)) {
				t.Fatalf("the reason names the file again: %v", got["reason"])
			}
		})
	}
}

func TestARefusedSSHSectionIsToldBesideItsCluster(t *testing.T) {
	got := filesOf(t, goodCluster+"    ssh: {nodez: {}}\n")[0]
	sections := got["ssh"].([]any)
	if got["state"] != "read" || len(sections) != 1 || sections[0].(map[string]any)["cluster"] != "east" {
		t.Fatalf("%v", got)
	}
}

func TestARefusedSSHSectionQuotesNoValueOfTheWrongType(t *testing.T) {
	got := filesOf(t, goodCluster+"    ssh: {user: root, port: s3cr3t-value}\n")[0]
	reason := got["ssh"].([]any)[0].(map[string]any)["reason"].(string)
	if strings.Contains(reason, "s3cr3t") || !strings.Contains(reason, "ssh: line 6: a value of the wrong type") {
		t.Fatalf("%q", reason)
	}
}

func TestAClusterInTwoFilesFailsTheSecond(t *testing.T) {
	got := filesOf(t, goodCluster, goodCluster)
	if got[0]["state"] != "read" || got[1]["state"] != "failed" || !strings.Contains(got[1]["reason"].(string), "defined in both") {
		t.Fatalf("%v", got)
	}
}
