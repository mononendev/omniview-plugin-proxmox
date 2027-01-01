package proxmox

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	requestTimeout = 30 * time.Second
	// maxResponseBytes bounds a single API response body.
	maxResponseBytes = 64 << 20
)

// ResourceType is the type filter accepted by GET /cluster/resources.
type ResourceType string

const (
	ResourceTypeVM      ResourceType = "vm" // qemu and lxc guests
	ResourceTypeNode    ResourceType = "node"
	ResourceTypeStorage ResourceType = "storage"
)

// Entry is one native API object. Raw is the object as the API gave it, but for the list in a storage's content,
// which the API gives in no fixed order and which is sorted (sortedContent); ID is the field of it that identifies
// the object within its kind.
type Entry struct {
	ID  string
	Raw json.RawMessage
	// Incarnation tells the object from an earlier one that had the same ID.
	// It is empty when Proxmox reports nothing that does, or when that could
	// not be read.
	Incarnation string
	// Derived holds the facts the plugin derived for the entry's checks; nil
	// for none.
	Derived *resourcev2.DerivedFacts
}

// ClusterResource is one /cluster/resources entry; Type routes it to a kind.
type ClusterResource struct {
	Entry
	Type string
}

// Version is the GET /version payload.
type Version struct {
	Version string `json:"version"`
	Release string `json:"release"`
	RepoID  string `json:"repoid"`
}

// APIError is a non-2xx response from the Proxmox API.
type APIError struct {
	// Kind is what the request was: a read, or the kind of write.
	Kind       WriteKind
	StatusCode int
	// Reason is the HTTP reason phrase; Proxmox puts its error message there.
	Reason string
	// Errors holds Proxmox's per-parameter messages from a rejected request
	// (400 parameter verification failed), keyed by parameter name.
	Errors map[string]string
	// NotRun is the proof that Proxmox did not run the write (WriteNotRun).
	NotRun bool
	// proxmoxBody says that the body was Proxmox's JSON, not a proxy's page.
	proxmoxBody bool
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("proxmox api: %d %s", e.StatusCode, e.Reason)
	if len(e.Errors) == 0 {
		return msg
	}
	keys := make([]string, 0, len(e.Errors))
	for k := range e.Errors {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ": " + strings.TrimSpace(e.Errors[k])
	}
	return msg + " (" + strings.Join(parts, "; ") + ")"
}

// Client is a minimal, token-authenticated Proxmox VE API client.
type Client struct {
	ClusterID string
	base      *url.URL
	auth      string
	// tokenID is the API token, user@realm!name.
	tokenID string
	// console holds the optional user login for console sessions, which
	// PVE does not open for API tokens.
	console consoleLogin
	// shared holds the connections and the shared reads of this API identity; ref gives it back on Close.
	shared  *apiShared
	ref     *clientRef
	ceph    cephRoute
	storage guestDetailCache
	health  healthCache
	// heard is this client's last answer, for the check of the connection.
	heard heard
}

// NewClient builds a client for cluster. The token secret lives only in the
// Authorization header and never appears in errors.
func NewClient(c Cluster) (*Client, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	base, err := c.apiBase()
	if err != nil {
		return nil, err
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.InsecureSkipVerify} //nolint:gosec // explicit per-cluster opt-in
	var caPEM []byte
	if c.CAFile != "" {
		path, err := ExpandPath(c.CAFile)
		if err != nil {
			return nil, err
		}
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("cluster %q: read ca_file: %w", c.ID, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("cluster %q: ca_file contains no PEM certificates", c.ID)
		}
		tlsCfg.RootCAs = pool
		caPEM = pem
	}

	// Last, so that a client that fails to build holds no reference. No session cache: every connection verifies
	// the server's certificate, as it always did.
	client := &Client{
		ClusterID: c.ID,
		base:      base,
		auth:      "PVEAPIToken=" + c.TokenID + "=" + c.TokenSecret,
		tokenID:   c.TokenID,
		console:   consoleLoginFor(c),
		shared:    acquireShared(keyOf(c, caPEM), tlsCfg),
	}
	client.ref = newClientRef(client, client.shared)
	return client, nil
}

// Close gives back the client's share of the connections; the last client of an API identity closes them.
func (c *Client) Close() {
	if c.ref != nil {
		c.ref.release()
	}
}

// Version returns the API server version; it doubles as the auth check.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	// The check of a connection is not a background read: it must not wait behind one.
	err := c.get(forAction(ctx), "/version", nil, &v)
	return v, err
}

// ClusterResources lists cluster-wide resources of one type, read now.
func (c *Client) ClusterResources(ctx context.Context, typ ResourceType) ([]ClusterResource, error) {
	return c.fetchResources(ctx, typ)
}

// fetchResources reads /cluster/resources; an empty typ asks for every type.
func (c *Client) fetchResources(ctx context.Context, typ ResourceType) ([]ClusterResource, error) {
	var raw []json.RawMessage
	var query url.Values
	if typ != "" {
		query = url.Values{"type": {string(typ)}}
	}
	if err := c.get(ctx, "/cluster/resources", query, &raw); err != nil {
		return nil, err
	}
	out := make([]ClusterResource, 0, len(raw))
	for _, r := range raw {
		if typ == "" {
			// The list of every type also holds entries the plugin has no use for (pools, SDN zones, networks):
			// one of them that does not decode is not a failure of the lists it has no part in.
			var kind struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(r, &kind) == nil && !usedResourceType(kind.Type) {
				continue
			}
		}
		var head struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(r, &head); err != nil {
			return nil, fmt.Errorf("decode cluster resource: %w", err)
		}
		if head.Type == "storage" {
			r = sortedContent(r)
		}
		out = append(out, ClusterResource{Entry: Entry{ID: head.ID, Raw: r}, Type: head.Type})
	}
	return out, nil
}

// sortedContent gives a storage entry with the list in its "content" ("iso,backup,vztmpl") in sorted order. pveproxy
// gives the list in a different order from one read to the next, and an entry that differs in bytes is a change to
// every source that compares them. Only the bytes of that one value change: the rest of the entry stays as the
// API wrote it, and an entry whose content is sorted already, or is no string, is returned as it is.
func sortedContent(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return raw
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return raw
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return raw
		}
		if key != "content" {
			continue
		}
		var content string
		if json.Unmarshal(value, &content) != nil {
			return raw
		}
		parts := strings.Split(content, ",")
		if slices.IsSorted(parts) {
			return raw
		}
		slices.Sort(parts)
		sorted, err := json.Marshal(strings.Join(parts, ","))
		if err != nil {
			return raw
		}
		end := int(dec.InputOffset())
		start := end - len(value)
		return slices.Concat(raw[:start:start], sorted, raw[end:])
	}
	return raw
}

// usedResourceType says whether the plugin lists entries of the type of /cluster/resources. An entry of such a
// type that does not decode is an error, as it always was; any other is left out.
func usedResourceType(t string) bool {
	switch t {
	case "node", "storage", "qemu", "lxc":
		return true
	}
	return false
}

func (c *Client) get(ctx context.Context, path string, query url.Values, into any) error {
	return c.do(ctx, notAWrite, http.MethodGet, path, query, nil, into)
}

// post sends a form-encoded POST of kind; into, if not nil, receives the data.
func (c *Client) post(ctx context.Context, kind WriteKind, path string, form url.Values, into any) error {
	return c.do(ctx, kind, http.MethodPost, path, nil, form, into)
}

// put sends a form-encoded PUT of kind; into, if not nil, receives the data.
func (c *Client) put(ctx context.Context, kind WriteKind, path string, form url.Values, into any) error {
	return c.do(ctx, kind, http.MethodPut, path, nil, form, into)
}

// del sends a DELETE of kind with query parameters; into, if not nil, receives the data.
func (c *Client) del(ctx context.Context, kind WriteKind, path string, query url.Values, into any) error {
	return c.do(ctx, kind, http.MethodDelete, path, query, nil, into)
}

// do sends one API request with the token. form, when not nil, is the
// urlencoded body. into, when not nil, receives the response's data, which
// must be present; with a nil into the data is ignored (writes often answer
// null).
func (c *Client) do(ctx context.Context, kind WriteKind, method, path string, query, form url.Values, into any) error {
	err := c.send(ctx, c.authorizeToken, kind, method, path, query, form, into)
	// Only a request with the token says anything of the token; the console's login does not come through here.
	c.heard.note(err, into != nil)
	return err
}

// endpoint returns the URL of an API path. Callers build paths from
// url.PathEscape'd segments, so path is taken as escaped: setting it as
// URL.Path would escape it again (a UPID's "!" would reach Proxmox as %21
// inside the segment and name no task).
func (c *Client) endpoint(path string) (url.URL, error) {
	u := *c.base
	raw := strings.TrimSuffix(u.EscapedPath(), "/") + path
	unescaped, err := url.PathUnescape(raw)
	if err != nil {
		return url.URL{}, fmt.Errorf("api path %q: %w", path, err)
	}
	u.Path, u.RawPath = unescaped, raw
	return u, nil
}

func (c *Client) authorizeToken(req *http.Request) {
	req.Header.Set("Authorization", c.auth)
}

// send is do with the request's credentials set by authorize. It records a
// span, a log line and metrics per call; none carries a body, header, query
// or provider error text.
func (c *Client) send(ctx context.Context, authorize func(*http.Request), kind WriteKind, method, path string, query, form url.Values, into any) error {
	if method != http.MethodGet {
		// A read that began before the write must not be used after it, and one that begins while it runs may see
		// either state: neither is shared.
		c.shared.resources.invalidate()
		defer c.shared.resources.invalidate()
	}
	route := apiRoute(path)
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", method),
		attribute.String("proxmox.api.route", route),
	}
	if c.ClusterID != "" {
		attrs = append(attrs, attribute.String("proxmox.cluster_id", c.ClusterID))
	}
	ctx, span := Tracer().Start(ctx, "proxmox.api.request", trace.WithAttributes(attrs...))
	start := time.Now()
	status, respBytes, err := c.exchange(ctx, authorize, kind, method, path, query, form, into)
	elapsed := time.Since(start)

	if status > 0 {
		span.SetAttributes(attribute.Int("http.response.status_code", status))
	}
	span.SetAttributes(attribute.Int64("response_bytes", respBytes))
	EndSpan(span, err)

	APICall(metricOperation(method), apiMetricOutcome(status, err), elapsed)

	fields := []any{
		"method", method,
		"route", route,
		"status", status,
		"duration_ms", durationMs(elapsed),
		"cluster_id", c.ClusterID,
	}
	if err != nil {
		outcome, class, _ := ClassifyError(err)
		fields = append(fields, "outcome", outcome, "error_class", class)
	}
	switch {
	case status >= 500:
		pkgLogger().Warnw(ctx, "proxmox api server error", fields...)
	case err != nil && warnClass(err):
		pkgLogger().Warnw(ctx, "proxmox api request failed", fields...)
	default:
		pkgLogger().Debugw(ctx, "proxmox api request", fields...)
	}
	return err
}

// exchange performs the request and returns the HTTP status (0 when no
// response arrived) and the bytes read from the response body.
func (c *Client) exchange(ctx context.Context, authorize func(*http.Request), kind WriteKind, method, path string, query, form url.Values, into any) (status int, respBytes int64, err error) {
	u, err := c.endpoint(path)
	if err != nil {
		return 0, 0, err
	}
	u.RawQuery = query.Encode()

	// The same connections serve every request; the class only bounds how many of its requests run at once, so
	// that slow background reads cannot hold up the list, an action or the connection check.
	p := c.shared.pool
	cl := classBackground
	switch {
	case method != http.MethodGet || isAction(ctx):
		cl = classAction
	case path == "/cluster/resources":
		cl = classList
	}
	release, err := p.acquire(ctx, cl)
	if err != nil {
		return 0, 0, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return 0, 0, err
	}
	authorize(req)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	var track connTrack
	defer track.done()
	resp, err := p.http.Do(req.WithContext(httptrace.WithClientTrace(ctx, track.trace())))
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	status = resp.StatusCode
	counted := &countingReader{r: resp.Body}
	defer func() { respBytes = counted.n }()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		reason := strings.TrimSpace(strings.TrimPrefix(resp.Status, fmt.Sprint(resp.StatusCode)))
		apiErr := &APIError{Kind: kind, StatusCode: resp.StatusCode, Reason: reason}
		var failure struct {
			Errors map[string]string `json:"errors"`
		}
		if json.NewDecoder(io.LimitReader(counted, maxResponseBytes)).Decode(&failure) == nil {
			apiErr.Errors, apiErr.proxmoxBody = failure.Errors, true
		}
		apiErr.NotRun = kind == TaskWrite && apiErr.refusedTask()
		_, _ = io.Copy(io.Discard, io.LimitReader(counted, maxResponseBytes))
		return status, 0, apiErr
	}

	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Total int             `json:"total"`
	}
	if err := json.NewDecoder(io.LimitReader(counted, maxResponseBytes)).Decode(&envelope); err != nil {
		return status, 0, fmt.Errorf("decode %s response: %w", path, err)
	}
	if p, ok := into.(*paged); ok {
		p.total = envelope.Total
		into = p.into
	}
	if into == nil {
		return status, 0, nil
	}
	if len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return status, 0, fmt.Errorf("proxmox api: %s returned no data", path)
	}
	if err := json.Unmarshal(envelope.Data, into); err != nil {
		return status, 0, fmt.Errorf("decode %s data: %w", path, err)
	}
	return status, 0, nil
}

// WriteKind is what a write request does in Proxmox VE, which decides what an error answer to it proves. Every write
// says its kind: post, put and del take one.
type WriteKind int

const (
	// notAWrite is a read, a login or a console, whose outcome nobody judges.
	notAWrite WriteKind = iota
	// TaskWrite starts a worker: power actions, create, clone, migrate, snapshot create, rollback and delete, and
	// delete. Proxmox checks the request before it forks the worker, and the worker waits for the parent's go, so
	// Proxmox's own refusal (a 4xx other than 408, or a 500 with its reason in the status line) and pveproxy's
	// refusals before it forwards the request (501, 595) prove that nothing was done. The exception is a 500 about
	// the node's task list under /var/log/pve/tasks/, which the parent writes after it let the worker go. Every other
	// 5xx (a proxy's 502, 503, 504, 520, 524, pveproxy's 596 and above) is an answer that was lost.
	TaskWrite
	// ConfigWrite edits a configuration synchronously, key after key (PUT …/config): an error can come after some
	// keys were written, so its status proves nothing. The client reads the configuration again (UpdateGuestConfig).
	ConfigWrite
	// AgentWrite hands a command to the guest agent, which can run it after Proxmox gave up waiting: Proxmox's
	// answer never proves that it did not run.
	AgentWrite
)

// refusedTask reports whether the answer to a TaskWrite is a refusal before any work.
func (e *APIError) refusedTask() bool {
	switch code := e.StatusCode; {
	case code == http.StatusRequestTimeout:
		return false
	case code >= 400 && code < 500, code == http.StatusNotImplemented, code == 595:
		return true
	case code == http.StatusInternalServerError:
		// The only error after the worker was let go is the parent's record of it among the node's active tasks.
		return e.ownReason() && !strings.Contains(e.Reason, "/var/log/pve/tasks/")
	}
	return false
}

// ownAnswer says that Proxmox's handler answered, and so has ended: a 4xx other than 408, or a 500 with its own
// reason, with its JSON body. A proxy's answer, a timeout and pveproxy's own codes leave the handler working.
func (e *APIError) ownAnswer() bool {
	switch code := e.StatusCode; {
	case !e.proxmoxBody, code == http.StatusRequestTimeout:
		return false
	case code >= 400 && code < 500:
		return true
	}
	return e.StatusCode == http.StatusInternalServerError && e.ownReason()
}

// ConfigModified reports whether err is Proxmox's refusal of a configuration edit whose digest is not the one of the
// configuration any more: it compares them before it writes anything. qemu-server says "checksum mismatch (file change
// by other user?)", pve-container (PVE::Tools::assert_if_modified) "detected modified configuration - file changed by
// other user? Try again.", in PVE 8 and 9.
func ConfigModified(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Kind == ConfigWrite && apiErr.StatusCode == http.StatusInternalServerError &&
		apiErr.ownReason() && (strings.HasPrefix(apiErr.Reason, "detected modified configuration") ||
		strings.HasPrefix(apiErr.Reason, "checksum mismatch"))
}

// ownReason says that the status line holds Proxmox's own message, which it puts there with a JSON body, and not a
// proxy's word for the status.
func (e *APIError) ownReason() bool {
	return e.proxmoxBody && e.Reason != "" && e.Reason != http.StatusText(e.StatusCode)
}

// ProxmoxAnswered reports whether err is the answer of Proxmox VE's own handler (ownAnswer), not of a proxy, of
// pveproxy for a node it could not reach, a timeout or a lost connection.
func ProxmoxAnswered(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.ownAnswer()
}

// WriteNotRun reports whether err proves that Proxmox did not run a write: NotRun of its APIError, which the kind
// of the write decides.
func WriteNotRun(err error) bool {
	var apiErr *APIError
	// A write that never got a slot, or a connection, was never sent.
	var unsent *notSentError
	return errors.As(err, &apiErr) && apiErr.NotRun || isBusy(err) || errors.As(err, &unsent)
}

// IsStatus reports whether err is an APIError with the given HTTP status.
func IsStatus(err error, status int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// paged wraps a do target for endpoints that report the full result count in
// the envelope's "total" beside a page of data (e.g. syslog).
type paged struct {
	into  any
	total int
}
