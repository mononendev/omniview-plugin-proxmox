package resource

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/plugin/nodeaccess"
	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// SettingConfigFiles is the plugin setting listing cluster config files.
const SettingConfigFiles = "config_files"

// DefaultConfigFile is the initial value of SettingConfigFiles.
const DefaultConfigFile = "~/.config/omniview-proxmox/clusters.yaml"

// Connection.Data keys. The token secret is deliberately absent: CreateClient
// re-reads it from the config file so it never crosses the plugin boundary.
const (
	dataURL        = "url"
	dataTokenID    = "token_id"
	dataInsecure   = "insecure_skip_verify"
	dataConfigFile = proxmox.ConnectionDataConfigFile
	// dataSSH says whether the cluster has an ssh section, and dataShell is
	// the shell mode its Shell button opens. Connection data holds no SSH
	// path, user or key; the node's SSH actions show what one node uses.
	dataSSH = "ssh_enabled"
	// dataBroker says whether the cluster lets the plugin run the broker.
	dataBroker = "broker_enabled"
	dataShell  = "shell_default"
)

// lifecycle owns one API client per started connection. Starting a
// connection checks the API token and records whether the cluster runs Ceph.
func lifecycle(configFiles func() ([]string, error), ceph *cephState) *resourcev2.Lifecycle[proxmox.Client] {
	// managers holds the SSH manager of each started generation, by its
	// client: a stop closes its own generation's manager, not a newer one
	// that a restart registered under the same connection ID.
	var managers sync.Map
	return &resourcev2.Lifecycle[proxmox.Client]{
		LoadConnections: func(ctx context.Context) ([]types.Connection, error) {
			files, err := configFiles()
			if err != nil {
				resLog().Warnw(ctx, "proxmox config files setting unreadable", "outcome", "failure", "error_class", "other")
				return nil, fmt.Errorf("read %s setting: %w", SettingConfigFiles, err)
			}
			connections, err := loadConnections(ctx, files)
			if err != nil {
				return nil, &resourcev2.ResourceOperationError{
					Code: "INVALID_INPUT", Title: "Cluster files not loaded", Message: err.Error(), Err: err,
					Suggestions: []string{"Fix the file it names; until then, no cluster of those files is listed."},
				}
			}
			return connections, nil
		},
		CreateClient: func(ctx context.Context, conn types.Connection) (*proxmox.Client, error) {
			trace.SpanFromContext(ctx).AddEvent("create_client", trace.WithAttributes(attribute.String("proxmox.cluster_id", conn.ID)))
			client, err := newClient(&conn)
			if err != nil {
				resLog().Warnw(ctx, "proxmox client creation failed", append([]any{"cluster_id", conn.ID}, resClassFields(err)...)...)
				return nil, err
			}
			resLog().Debugw(ctx, "proxmox client created", "cluster_id", conn.ID)
			return client, nil
		},
		DestroyClient: func(_ context.Context, client *proxmox.Client) error {
			client.Close()
			return nil
		},
		CheckConnection: checkConnection,
		OnStart: func(ctx context.Context, conn types.Connection, client *proxmox.Client) error {
			ctx, span := proxmox.Tracer().Start(ctx, "proxmox.connection.start")
			span.SetAttributes(attribute.String("proxmox.cluster_id", conn.ID))
			start := time.Now()
			finish := func(err error, hasCeph bool) error {
				// A start is over: the answers it heard are not the answer of a later check, whose first is the real call.
				client.ForgetAnswers()
				span.SetAttributes(attribute.Bool("proxmox.ceph.present", hasCeph))
				resEndConnection(span, err)
				if err != nil {
					resLog().Warnw(ctx, "proxmox connection start failed", append([]any{"cluster_id", conn.ID, "duration_ms", time.Since(start).Milliseconds()}, resClassFields(err)...)...)
					return connectError(err)
				}
				resLog().Infow(ctx, "proxmox connected", "cluster_id", conn.ID, "ceph", hasCeph, "duration_ms", time.Since(start).Milliseconds())
				return nil
			}
			if _, err := client.Version(ctx); err != nil {
				return finish(err, false)
			}
			span.AddEvent("version")
			hasCeph, err := probeCeph(ctx, client)
			if err != nil {
				return finish(err, false)
			}
			span.AddEvent("ceph_probe", trace.WithAttributes(attribute.Bool("proxmox.ceph.present", hasCeph)))
			ssh, err := sshSection(&conn)
			if err != nil {
				return finish(err, hasCeph)
			}
			// A start that is over records nothing: the next one may have.
			if err := ctx.Err(); err != nil {
				return finish(err, false)
			}
			// SSH connects nothing yet: a node is dialed when a shell needs it.
			m, err := nodeaccess.New(conn.ID, ssh, client)
			if err != nil {
				return finish(err, hasCeph)
			}
			managers.Store(client, m)
			nodeaccess.Register(conn.ID, m)
			// The cluster's identifier needs Sys.Audit on /: a token without it
			// connects all the same, and its findings are the connection's own.
			quorum, _ := client.ClusterQuorum(ctx)
			ceph.set(conn.ID, cephProbe{client: client, ceph: hasCeph, clusterID: quorum.ClusterID})
			return finish(nil, hasCeph)
		},
		OnStop: func(_ context.Context, conn types.Connection, client *proxmox.Client) error {
			ceph.forget(conn.ID, client)
			if m, ok := managers.LoadAndDelete(client); ok {
				// Ends every SSH shell of the connection before its client goes.
				nodeaccess.Unregister(conn.ID, m.(*nodeaccess.Access))
			}
			return nil
		},
	}
}

// cephAbsent is how Proxmox VE says that a node has no Ceph: its packages are
// not installed (`binary not installed: /usr/bin/ceph-mon`), `pveceph init`
// never ran (`pveceph configuration not initialized`, `… not enabled`), or
// there is no ceph.conf to connect with (`Supplied ceph config doesn't exist`,
// `rados_connect failed - No such file or directory`). A ceph.conf that is
// there and broken is a Ceph that is lost.
var cephAbsent = regexp.MustCompile(`binary not installed|pveceph configuration not (?:initialized|enabled)|ceph config doesn't exist|rados_connect failed - No such file or directory`)

// probeCeph reports whether the connection offers the Ceph kinds: an online
// node answers `ceph status`. A cluster without Ceph is not an error: it has
// no Ceph kinds. A token that may not read Ceph cannot tell whether the
// cluster runs it: it connects, and its Ceph kinds say that they cannot be
// read. Only Proxmox VE's own answers decide: a node that could not be asked
// (pveproxy's 595, a timeout, a lost connection) says nothing, and with no
// answer at all the Ceph kinds are offered: their later reads say what is
// there.
func probeCeph(ctx context.Context, client *proxmox.Client) (bool, error) {
	_, err := client.CephStatus(ctx)
	var unavailable *proxmox.CephUnavailableError
	switch {
	case err == nil, proxmox.IsStatus(err, http.StatusForbidden):
		return true, nil
	case errors.As(err, &unavailable):
		// Only a node that says Ceph is not installed or not set up says that
		// the cluster has none. Any other answer (monitors down, a timeout of
		// rados) is a Ceph that is lost: its kinds say so.
		absent := false
		for _, nodeErr := range unavailable.Errs {
			switch {
			case !proxmox.ProxmoxAnswered(nodeErr):
			case cephAbsent.MatchString(nodeErr.Error()):
				absent = true
			default:
				return true, nil
			}
		}
		return !absent, nil
	default:
		return false, err
	}
}

func loadConnections(ctx context.Context, files []string) ([]types.Connection, error) {
	connections := make([]types.Connection, 0, len(files))
	owner := make(map[string]string)
	for i, file := range files {
		clusters, err := proxmox.LoadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			// A listed config file that does not exist yet is not an error.
			resLog().Debugw(ctx, "proxmox config file missing", "config_index", i)
			continue
		}
		if err != nil {
			resLog().Warnw(ctx, "proxmox config file unreadable", append([]any{"config_index", i}, resClassFields(err)...)...)
			return nil, err
		}
		for _, c := range clusters {
			if prev, dup := owner[c.ID]; dup {
				return nil, duplicateCluster(c.ID, prev, file)
			}
			owner[c.ID] = file
			conn, err := types.NewConnection(types.ConnectionOpts{
				ID:   c.ID,
				Name: c.Name,
				// The UI shows these on the connection cards; the secret is not among them.
				Labels: map[string]any{
					"url":        c.URL,
					"token_id":   c.TokenID,
					"tls_verify": strconv.FormatBool(!c.InsecureSkipVerify),
				},
				Data: map[string]any{
					dataURL:        c.URL,
					dataTokenID:    c.TokenID,
					dataInsecure:   c.InsecureSkipVerify,
					dataConfigFile: file,
					dataSSH:        c.SSH != nil,
					dataBroker:     c.SSH != nil && c.SSH.Broker.Enabled,
					dataShell:      shellDefault(c.SSH),
				},
			})
			if err != nil {
				return nil, err
			}
			connections = append(connections, *conn)
		}
	}
	resLog().Debugw(ctx, "proxmox connections loaded", "files", len(files), "connections", len(connections))
	sort.Slice(connections, func(i, j int) bool { return connections[i].Name < connections[j].Name })
	return connections, nil
}

func duplicateCluster(id, first, second string) error {
	return fmt.Errorf("cluster id %q is defined in both %s and %s", id, first, second)
}

// shellDefault is the mode a cluster's Shell button opens: its ssh
// section's choice, else the API console.
func shellDefault(ssh *sshsection.Section) string {
	if ssh == nil {
		return sshsection.ShellTermproxy
	}
	return ssh.DefaultShell()
}

// sshSection reads the cluster's ssh section from its config file, as the
// connection starts.
func sshSection(conn *types.Connection) (*sshsection.Section, error) {
	file, _ := conn.Data[dataConfigFile].(string)
	if file == "" {
		return nil, fmt.Errorf("connection %q has no %s", conn.ID, dataConfigFile)
	}
	cluster, err := proxmox.FindCluster(file, conn.ID)
	if err != nil {
		return nil, err
	}
	if cluster.SSHInvalid != "" {
		return nil, &resourcev2.ResourceOperationError{
			Code: "INVALID_INPUT", Title: "Invalid ssh section", Message: cluster.SSHInvalid,
			Suggestions: []string{"Fix the cluster's ssh section, or remove it to connect without SSH."},
			Err:         errors.New(cluster.SSHInvalid),
		}
	}
	return cluster.SSH, nil
}

// newClient builds a client for conn, reading its token secret from the
// connection's config file.
func newClient(conn *types.Connection) (*proxmox.Client, error) {
	file, _ := conn.Data[dataConfigFile].(string)
	if file == "" {
		return nil, fmt.Errorf("connection %q has no %s", conn.ID, dataConfigFile)
	}
	cluster, err := proxmox.FindCluster(file, conn.ID)
	if err != nil {
		return nil, err
	}
	return proxmox.NewClient(cluster)
}

// answerMaxAge is how old an answer of the API may be to serve as the answer of the check of the connection. It is a
// variable so that a test can shorten it.
var answerMaxAge = 15 * time.Second

func checkConnection(ctx context.Context, conn types.Connection, client *proxmox.Client) (types.ConnectionStatus, error) {
	ctx, span := proxmox.Tracer().Start(ctx, "proxmox.connection.check")
	span.SetAttributes(attribute.String("proxmox.cluster_id", conn.ID))
	status := types.ConnectionStatus{Connection: &conn}
	// A check that dials a new connection takes 2.4 s at best on a link of 800 ms and 10 s after one lost packet, while
	// the plugin's own reads are answered all the time. An answer of the API to this client's own token that arrived in
	// the last answerMaxAge is the answer of the check. An outage therefore shows at most answerMaxAge later; a
	// 401 or 403 since then cancels it, and a client that was just made (a start, a changed configuration) has heard
	// nothing, so its first check is the real call.
	if age, ok := client.RecentAnswer(answerMaxAge); ok {
		status.Status = types.ConnectionStatusConnected
		status.Details = fmt.Sprintf("Connected to the Proxmox VE API (answered %d s ago)", int(age.Seconds()))
		span.SetAttributes(attribute.String("status", string(status.Status)), attribute.String("source", "recent answer"))
		proxmox.EndSpan(span, nil)
		proxmox.ConnectionCheck("connected")
		resLog().Debugw(ctx, "proxmox connection check", "cluster_id", conn.ID, "status", string(status.Status), "answered_s_ago", int(age.Seconds()))
		return status, nil
	}
	if _, err := client.Version(ctx); err != nil {
		failure := classifyConnectionError(err)
		status.Status, status.Error, status.Details = failure.status, failure.title, failure.details
		span.SetAttributes(attribute.String("status", string(failure.status)), attribute.String("error_code", failure.code))
		proxmox.EndSpan(span, err)
		proxmox.ConnectionCheck(strings.ToLower(failure.code))
		resLog().Warnw(ctx, "proxmox connection check failed", append([]any{"cluster_id", conn.ID, "status", string(failure.status)}, resClassFields(err)...)...)
		return status, nil
	}
	status.Status = types.ConnectionStatusConnected
	status.Details = "Connected to the Proxmox VE API"
	span.SetAttributes(attribute.String("status", string(status.Status)))
	proxmox.EndSpan(span, nil)
	proxmox.ConnectionCheck("connected")
	resLog().Debugw(ctx, "proxmox connection check", "cluster_id", conn.ID, "status", string(status.Status))
	return status, nil
}

// resEndConnection records the classification of a failed start on span:
// the connection failure's resource error code next to the Proxmox class.
func resEndConnection(span trace.Span, err error) {
	if err != nil {
		span.SetAttributes(attribute.String("error_code", classifyConnectionError(err).code))
	}
	proxmox.EndSpan(span, err)
}

// connectError is a failed connection start, classified like a check. An
// error that is already a resource error keeps its own words.
func connectError(err error) error {
	if _, ok := errors.AsType[*resourcev2.ResourceOperationError](err); ok {
		return err
	}
	failure := classifyConnectionError(err)
	return &resourcev2.ResourceOperationError{Err: err, Code: failure.code, Title: failure.title, Message: failure.details}
}

// connectionFailure is a failed API call as a connection status (checks)
// and a resource error code (starts).
type connectionFailure struct {
	status         types.ConnectionStatusCode
	code           string
	title, details string
}

func classifyConnectionError(err error) connectionFailure {
	var (
		dnsErr      *net.DNSError
		netErr      net.Error
		unknownCA   x509.UnknownAuthorityError
		hostname    x509.HostnameError
		certInvalid x509.CertificateInvalidError
	)
	switch {
	case proxmox.IsBusy(err):
		// Pending says nothing of the server: the host asks again.
		return connectionFailure{types.ConnectionStatusPending, "BUSY", "Busy",
			"Requests of Omniview to the Proxmox API are still waiting for an answer; the cluster was not asked."}
	case proxmox.IsStatus(err, http.StatusUnauthorized):
		return connectionFailure{types.ConnectionStatusUnauthorized, "UNAUTHORIZED", "Unauthorized",
			"The API token was rejected. Check token_id and token_secret."}
	case proxmox.IsStatus(err, http.StatusForbidden):
		return connectionFailure{types.ConnectionStatusForbidden, "FORBIDDEN", "Forbidden",
			"The API token lacks permission. Grant it at least PVEAuditor on /."}
	case errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &certInvalid):
		return connectionFailure{types.ConnectionStatusError, "CERTIFICATE_ERROR", "Certificate rejected",
			"The server certificate is not trusted. Set ca_file to the cluster CA (/etc/pve/pve-root-ca.pem)."}
	case errors.As(err, &dnsErr):
		return connectionFailure{types.ConnectionStatusNotFound, "CONNECTION_ERROR", "Host not found",
			"The API host name did not resolve."}
	case errors.As(err, &netErr) && netErr.Timeout():
		return connectionFailure{types.ConnectionStatusTimeout, "TIMEOUT", "Timed out",
			"The Proxmox API did not respond in time."}
	default:
		_, class, _ := proxmox.ClassifyError(err)
		return connectionFailure{types.ConnectionStatusUnavailable, "CONNECTION_ERROR", "Unavailable",
			"Could not reach the Proxmox API (" + class + ")."}
	}
}
