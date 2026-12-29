// Package proxmox holds the cluster configuration and the minimal Proxmox VE
// API client used by the plugin.
package proxmox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// Cluster is one configured Proxmox VE API endpoint: a cluster or a
// standalone node. It becomes one Omniview connection.
type Cluster struct {
	// ID is the stable connection identifier. It must be unique across all
	// configured files.
	ID string `yaml:"id"`
	// Name is the display name. Defaults to ID.
	Name string `yaml:"name"`
	// URL is the API base, e.g. https://pve1.lan:8006. It must not include the
	// /api2/json path.
	URL string `yaml:"url"`
	// TokenID is the API token identifier, USER@REALM!TOKENNAME.
	TokenID string `yaml:"token_id"`
	// TokenSecret is the API token UUID secret.
	TokenSecret string `yaml:"token_secret"`
	// CAFile optionally pins a PEM bundle for the server certificate.
	CAFile string `yaml:"ca_file"`
	// InsecureSkipVerify disables TLS verification. Prefer CAFile.
	InsecureSkipVerify bool `yaml:"insecure_skip_verify"`
	// ConsoleUser optionally names a PVE user (USER@REALM, no TFA) whose
	// login ticket opens shells: PVE consoles reject API tokens.
	ConsoleUser string `yaml:"console_user"`
	// ConsolePassword is ConsoleUser's password. Exclusive with
	// ConsolePasswordFile.
	ConsolePassword string `yaml:"console_password"`
	// ConsolePasswordFile is a file holding ConsoleUser's password,
	// read (and trimmed) at each console login.
	ConsolePasswordFile string `yaml:"console_password_file"`
	// SSH enables SSH on the cluster's nodes. Nil leaves SSH off. The
	// section decodes strictly, with its own errors: see SSHInvalid.
	SSH *sshsection.Section `yaml:"-"`
	// SSHInvalid is why the cluster's ssh section was refused, with its
	// line; empty when it was read. One cluster's bad section leaves the
	// other clusters of the file loading.
	SSHInvalid string `yaml:"-"`
}

// SameAPI reports whether c and o reach the same API with the same
// credentials: everything but the ssh section, which the API client does
// not use.
func (c Cluster) SameAPI(o Cluster) bool {
	c.SSH, o.SSH = nil, nil
	c.SSHInvalid, o.SSHInvalid = "", ""
	return c == o
}

type configFile struct {
	Clusters []clusterEntry `yaml:"clusters"`
}

// clusterEntry is a cluster as the file holds it: its ssh section is kept
// as YAML and decoded on its own, so that its error stays the cluster's.
type clusterEntry struct {
	Cluster `yaml:",inline"`
	SSH     yaml.Node `yaml:"ssh"`
}

// ExpandPath resolves a leading ~ to the user's home directory.
func ExpandPath(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
}

// LoadFile reads and validates the clusters in one config file. A missing
// file yields no clusters and an error wrapping fs.ErrNotExist.
func LoadFile(path string) ([]Cluster, error) {
	resolved, err := ExpandPath(path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var cfg configFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse %s: %w", path, yamlError(err))
	}

	seen := make(map[string]struct{}, len(cfg.Clusters))
	clusters := make([]Cluster, len(cfg.Clusters))
	for i := range cfg.Clusters {
		c := &clusters[i]
		*c = cfg.Clusters[i].Cluster
		if node := &cfg.Clusters[i].SSH; node.Kind != 0 {
			section, err := sshsection.Decode(node)
			if typeErr := (*yaml.TypeError)(nil); errors.As(err, &typeErr) {
				err = fmt.Errorf("ssh: %w", yamlError(err))
			}
			if err != nil {
				c.SSHInvalid = fmt.Sprintf("%s: clusters[%d]: %v", filepath.Base(path), i, err)
			}
			c.SSH = section
		}
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: clusters[%d]: %w", path, i, err)
		}
		if _, dup := seen[c.ID]; dup {
			return nil, fmt.Errorf("%s: duplicate cluster id %q", path, c.ID)
		}
		seen[c.ID] = struct{}{}
		if c.Name == "" {
			c.Name = c.ID
		}
	}
	return clusters, nil
}

// ErrUnknownKey says that a config file has a key that this version of the plugin does not know.
var ErrUnknownKey = errors.New("unknown key")

var (
	unknownKey = regexp.MustCompile(`^line (\d+): field (.+) not found in type `)
	wrongType  = regexp.MustCompile(`^line (\d+): cannot unmarshal `)
	atLine     = regexp.MustCompile(`^line (\d+): `)
	// plainKey is a word that a person would write as a key; anything else can be a value in the wrong place.
	plainKey = regexp.MustCompile(`^[a-z][a-z_]{0,40}$`)
)

// yamlError words a decoding error for a person. A value of the file never gets into it: it can be a secret.
func yamlError(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		if strings.Contains(err.Error(), "anchor '") {
			return errors.New("a value that starts with * or & must be in quotes")
		}
		return err
	}
	lines := make([]string, 0, len(typeErr.Errors))
	unknown := false
	for _, line := range typeErr.Errors {
		if m := unknownKey.FindStringSubmatch(line); m != nil {
			unknown = true
			line := "line " + m[1] + ": unknown key"
			if plainKey.MatchString(m[2]) {
				line += " " + strconv.Quote(m[2])
			}
			lines = append(lines, line)
		} else if m := wrongType.FindStringSubmatch(line); m != nil {
			lines = append(lines, "line "+m[1]+": a value of the wrong type")
		} else if m := atLine.FindStringSubmatch(line); m != nil {
			lines = append(lines, "line "+m[1]+": a key that is there twice, or a value that does not fit")
		} else {
			lines = append(lines, "a value that does not fit")
		}
	}
	text := strings.Join(lines, "; ")
	if unknown {
		return &unknownKeyError{text}
	}
	return errors.New(text)
}

type unknownKeyError struct{ text string }

func (e *unknownKeyError) Error() string { return e.text }
func (e *unknownKeyError) Unwrap() error { return ErrUnknownKey }

// FindCluster loads path and returns the cluster with the given ID.
func FindCluster(path, id string) (Cluster, error) {
	clusters, err := LoadFile(path)
	if err != nil {
		return Cluster{}, err
	}
	for _, c := range clusters {
		if c.ID == id {
			return c, nil
		}
	}
	return Cluster{}, fmt.Errorf("cluster %q is no longer configured in %s", id, path)
}

func (c Cluster) validate() error {
	if c.ID == "" {
		return errors.New("id is required")
	}
	if c.TokenID == "" || !strings.Contains(c.TokenID, "!") {
		return fmt.Errorf("cluster %q: token_id must be USER@REALM!TOKENNAME", c.ID)
	}
	if c.TokenSecret == "" {
		return fmt.Errorf("cluster %q: token_secret is required", c.ID)
	}
	if err := c.validateConsole(); err != nil {
		return fmt.Errorf("cluster %q: %w", c.ID, err)
	}
	if _, err := c.apiBase(); err != nil {
		return fmt.Errorf("cluster %q: %w", c.ID, err)
	}
	return nil
}

// validateConsole checks the optional console login: a user with exactly one
// password source. Errors never include the password.
func (c Cluster) validateConsole() error {
	hasPassword := c.ConsolePassword != ""
	hasFile := c.ConsolePasswordFile != ""
	switch {
	case c.ConsoleUser == "" && (hasPassword || hasFile):
		return errors.New("console_password and console_password_file require console_user")
	case c.ConsoleUser == "":
		return nil
	case !strings.Contains(c.ConsoleUser, "@") || strings.Contains(c.ConsoleUser, "!"):
		return fmt.Errorf("console_user %q must be a user USER@REALM, not an API token", c.ConsoleUser)
	case hasPassword && hasFile:
		return errors.New("set only one of console_password and console_password_file")
	case !hasPassword && !hasFile:
		return errors.New("console_user requires console_password or console_password_file")
	}
	return nil
}

// apiBase returns the /api2/json base URL for the cluster. Its errors never quote the URL, any part of which can be a
// secret in the wrong place.
func (c Cluster) apiBase() (*url.URL, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		// The error of the parser quotes the URL, which can hold a password.
		return nil, errors.New("invalid url; write it as https://pve.lan:8006")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errors.New("url must use https")
	}
	if u.Host == "" {
		return nil, errors.New("url has no host")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("url must not include a path; use the server root such as https://pve.lan:8006")
	}
	if u.RawQuery != "" || u.User != nil {
		return nil, errors.New("url must not include credentials or a query")
	}
	u.Path = "/api2/json"
	return u, nil
}
