package sshsection

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// examples splits a testdata file into its documents, each named by its
// first comment line.
func examples(t *testing.T, file string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(string(data), "\n---\n")[1:]
	out := make(map[string]string, len(docs))
	for _, doc := range docs {
		name, _, _ := strings.Cut(strings.TrimPrefix(doc, "# "), "\n")
		if _, dup := out[name]; dup || name == "" {
			t.Fatalf("%s: example %q is not named once", file, name)
		}
		out[name] = doc
	}
	return out
}

func TestValidExamples(t *testing.T) {
	for name, doc := range examples(t, "testdata/valid.yaml") {
		if _, err := Parse([]byte(doc)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInvalidExamples(t *testing.T) {
	for name, doc := range examples(t, "testdata/invalid.yaml") {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The section is strict inside a file whose decoder is not.
func TestSectionIsStrictInsideALenientFile(t *testing.T) {
	var file struct {
		Clusters []struct {
			ID  string   `yaml:"id"`
			SSH *Section `yaml:"ssh"`
		} `yaml:"clusters"`
	}
	lenient := "clusters:\n  - id: a\n    other: kept\n    ssh:\n      user: root\n      identity_file: x\n"
	if err := yaml.Unmarshal([]byte(lenient), &file); err == nil || !strings.Contains(err.Error(), "line 6: ssh.identity_file is not a key") {
		t.Fatalf("an unknown key of the section decoded: %v", err)
	}
	if err := yaml.Unmarshal([]byte("clusters:\n  - id: a\n    ssh: {port: 22}\n"), &file); err == nil {
		t.Fatal("a section without user decoded")
	}
	if err := yaml.Unmarshal([]byte("clusters:\n  - id: a\n    ssh: {user: root, nodes: {pve1: {port: 2222}}}\n"), &file); err != nil ||
		file.Clusters[0].SSH.NodePort("pve1") != 2222 {
		t.Fatalf("a valid section: %+v, %v", file.Clusters[0].SSH, err)
	}
}

func TestMeaning(t *testing.T) {
	examples := examples(t, "testdata/valid.yaml")
	s, err := Parse([]byte(examples["every key of the section"]))
	if err != nil {
		t.Fatal(err)
	}
	if s.AgentEnabled() || s.DefaultShell() != ShellTermproxy || s.NodeUser("pve1") != "admin" || s.NodeUser("pve2") != "root" ||
		s.NodePort("pve1") != 22 || s.NodePort("pve2") != 2222 || len(s.Nodes["pve3"].Jump) != 2 {
		t.Fatalf("section = %+v", s)
	}
	for _, host := range []string{"pve1", "bastion.example.org"} {
		if keys, err := s.PinnedKeys(host); err != nil || len(keys) != 1 {
			t.Errorf("pins of %s = %v, %v", host, keys, err)
		}
	}
	if keys, _ := s.PinnedKeys("pve2"); keys != nil {
		t.Errorf("pve2 has pins %v", keys)
	}
	minimal, err := Parse([]byte(examples["only the account"]))
	if err != nil || !minimal.AgentEnabled() || minimal.DefaultShell() != ShellSSH || minimal.NodePort("pve1") != 0 {
		t.Fatalf("defaults: %+v, %v", minimal, err)
	}
}
