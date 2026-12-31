package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// lister returns every native entry of one kind.
type lister func(context.Context, *proxmox.Client) ([]proxmox.Entry, error)

// kind serves one resource type from a lister. Proxmox has no cheaper
// per-object read for most kinds, so Get, Enumerate and Source are built on
// the full list unless the kind has a getter. Kinds with writes add actions
// and mutations. Bodies are the native entries, plus a refsField
// object on guests and storage, identified by the lister's ID: Proxmox's own
// cluster-unique `id` for /cluster/resources kinds (qemu/100, node/pve1,
// storage/pve1/local), the Ceph name otherwise. Types have no identity or
// query dimensions: those IDs are unique within a connection's cluster.
type kind struct {
	typ string
	// label is the plural display name: "Virtual Machines".
	label string
	// noun names one object in messages: "virtual machine", "Ceph pool".
	noun             string
	list             lister
	acquireOnConnect bool
	sourceEnabled    bool
	// relationships are the edges the host graph extracts from the bodies.
	relationships []resourcev2.RelationshipDescriptor
	// guestType is qemu or lxc for guest kinds; empty otherwise.
	guestType string
	// getter reads one object by ID; nil scans the list.
	getter func(context.Context, *proxmox.Client, string) (proxmox.Entry, error)
	// writes adds actions and mutations; nil kinds are read-only.
	writes *kindWrites
}

// kindWrites are the write operations of a kind and their callbacks.
type kindWrites struct {
	operations  []resourcev2.Operation
	descriptors func() []sdkaction.Descriptor
	action      func(context.Context, *proxmox.Client, resourcev2.ActionRequest) (resourcev2.Value, error)
	mutate      func(context.Context, *proxmox.Client, resourcev2.MutationRequest) (resourcev2.Record, error)
	// preview answers the dry runs of the actions that declare one, and holds
	// their runs to its revision; nil for a kind without.
	preview func(context.Context, *proxmox.Client, resourcev2.ActionRequest) (sdkaction.Preview, error)
}

var _ resourcev2.ErrorClassifier = (*kind)(nil)

// clusterKind serves the /cluster/resources entries of one type, watched
// from connect, with refsField added where the type declares relationships.
func clusterKind(typ, label, noun string, apiType proxmox.ResourceType, entryType string) *kind {
	return &kind{
		typ:              typ,
		label:            label,
		noun:             noun,
		acquireOnConnect: true,
		sourceEnabled:    true,
		relationships:    relationshipsOf(entryType),
		list: func(ctx context.Context, client *proxmox.Client) ([]proxmox.Entry, error) {
			all, err := clusterResources(ctx, client, apiType)
			if err != nil {
				return nil, err
			}
			out := make([]proxmox.Entry, 0, len(all))
			for _, e := range all {
				if e.Type == entryType {
					out = append(out, e.Entry)
				}
			}
			details, err := addRefs(ctx, client, entryType, out)
			if err != nil {
				return nil, err
			}
			if err := addKeys(ctx, client, entryType, out); err != nil {
				return nil, err
			}
			if err := deriveFacts(ctx, client, entryType, out, details); err != nil {
				return nil, err
			}
			return out, nil
		},
	}
}

// guestKind serves the guests of guestType (qemu or lxc).
func guestKind(typ, label, noun, guestType string) *kind {
	k := clusterKind(typ, label, noun, proxmox.ResourceTypeVM, guestType)
	k.guestType = guestType
	k.writes = &kindWrites{
		operations: []resourcev2.Operation{
			resourcev2.OperationAction, resourcev2.OperationCreate,
			resourcev2.OperationDelete,
		},
		descriptors: k.actionDescriptors,
		action:      k.observeAction(k.action),
		mutate:      k.observeMutate(k.mutate),
		preview:     k.previewAction,
	}
	return k
}

// cephKind serves one Ceph kind from a Client method expression, e.g.
// (*proxmox.Client).CephPools. It is watched only once opened: Ceph state
// needs no polling until asked.
func cephKind(
	typ, label, noun string,
	method func(*proxmox.Client, context.Context) ([]proxmox.Entry, error),
) *kind {
	return &kind{
		typ:           typ,
		label:         label,
		noun:          noun,
		sourceEnabled: true,
		list: func(ctx context.Context, client *proxmox.Client) ([]proxmox.Entry, error) {
			return method(client, ctx)
		},
	}
}

// resourceType declares the kind's operations and best-effort source updates.
func (k *kind) resourceType() resourcev2.ResourceType {
	operations := []resourcev2.Operation{resourcev2.OperationGet, resourcev2.OperationEnumerate}
	if k.writes != nil {
		operations = append(operations, k.writes.operations...)
	}
	capabilities := make([]resourcev2.Capability, 0, len(operations)+1)
	for _, op := range operations {
		capabilities = append(capabilities, resourcev2.Capability{Operation: op, Scope: resourcev2.QueryScope{}})
	}
	if k.sourceEnabled {
		capabilities = append(capabilities, resourcev2.Capability{
			Operation: resourcev2.OperationSourceUpdates,
			Scope:     resourcev2.QueryScope{},
			Guarantee: resourcev2.ContinuityBestEffort,
		})
	}
	return resourcev2.ResourceType{
		Type:                  k.typ,
		DisplayName:           k.label,
		IdentityDimensions:    []resourcev2.Dimension{},
		QueryDimensions:       []resourcev2.Dimension{},
		Representations:       []resourcev2.Representation{nativeRepresentation()},
		DefaultRepresentation: representationID,
		Capabilities:          capabilities,
		AcquireOnConnect:      k.acquireOnConnect,
		Facts:                 factsOf(k.typ),
		Keys:                  keysOf(k.typ),
	}
}

// registration binds the kind's callbacks; it matches resourceType.
func (k *kind) registration() resourcev2.Registration[proxmox.Client] {
	r := resourcev2.Registration[proxmox.Client]{
		Type:            k.typ,
		Get:             k.get,
		Enumerate:       k.enumerate,
		ErrorClassifier: k,
	}
	if k.sourceEnabled {
		r.Source = k.source
	}
	if k.writes != nil {
		mutate, action := k.writes.mutate, k.writes.action
		if mutate != nil {
			r.Mutate = func(ctx context.Context, client *proxmox.Client, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				record, err := mutate(ctx, client, request)
				return record, writeOutcome(err)
			}
		}
		if k.writes.descriptors != nil {
			r.Action = func(ctx context.Context, client *proxmox.Client, request resourcev2.ActionRequest) (resourcev2.Value, error) {
				value, err := action(ctx, client, request)
				return value, writeOutcome(err)
			}
			r.Actions = k.writes.descriptors()
		}
		if k.writes.preview != nil {
			r.PreviewAction, r.PinsRevision = k.writes.preview, true
		}
	}
	return r
}

// writeOutcome tells the host that a write which Proxmox did not run was not made. Each handler sends at most one write
// request, and its kind decides what proves that Proxmox did not run it (proxmox.WriteNotRun): Proxmox's own refusal
// of a task write, an unchanged configuration after a config edit, never a command of the guest agent. Any other
// failure is judged by its class, which the handler chose so that a write that may have happened is not called refused.
func writeOutcome(err error) error {
	if proxmox.WriteNotRun(err) {
		return resourcev2.WriteRefused(err)
	}
	return err
}

func (k *kind) get(ctx context.Context, client *proxmox.Client, request resourcev2.GetRequest) (resourcev2.Record, error) {
	id := request.Reference.Address.ID
	if k.getter != nil {
		e, err := k.getter(ctx, client, id)
		var notFoundErr *proxmox.GuestNotFoundError
		switch {
		case errors.As(err, &notFoundErr), err == nil && e.ID != id:
			return resourcev2.Record{}, k.notFound(id)
		case err != nil:
			return resourcev2.Record{}, err
		}
		return k.record(request.Reference, e)
	}
	entries, err := k.fetch(ctx, client)
	if err != nil {
		return resourcev2.Record{}, err
	}
	for _, e := range entries {
		if e.ID == id {
			return k.record(request.Reference, e)
		}
	}
	return resourcev2.Record{}, k.notFound(id)
}

// enumerate pages through the kind sorted by ID. The cursor is the last ID
// of the previous page, so an object added or removed between pages shifts
// no other object onto or off a page.
func (k *kind) enumerate(
	ctx context.Context,
	client *proxmox.Client,
	request resourcev2.EnumerateRequest,
) (resourcev2.SourcePage, error) {
	entries, err := k.fetch(ctx, client)
	if err != nil {
		return resourcev2.SourcePage{}, err
	}
	slices.SortFunc(entries, func(a, b proxmox.Entry) int { return strings.Compare(a.ID, b.ID) })
	start := 0
	if request.Cursor != nil {
		after := *request.Cursor
		start, _ = slices.BinarySearchFunc(entries, after, func(e proxmox.Entry, id string) int {
			return strings.Compare(e.ID, id)
		})
		if start < len(entries) && entries[start].ID == after {
			start++
		}
	}
	size := int(request.PageSize)
	if size == 0 || size > resourcev2.MaxPageRecords {
		size = resourcev2.MaxPageRecords
	}
	end := min(start+size, len(entries))

	target := request.Target
	records := make([]resourcev2.Record, 0, end-start)
	for _, e := range entries[start:end] {
		rec, err := k.record(reference(target.Provider, target.Authority, target.Type, e.ID), e)
		if err != nil {
			return resourcev2.SourcePage{}, err
		}
		records = append(records, rec)
	}
	total := strconv.Itoa(len(entries))
	page := resourcev2.SourcePage{
		Records:     records,
		Count:       resourcev2.Count{Kind: "exact", Value: &total},
		Coverage:    resourcev2.Coverage{Kind: "complete"},
		Consistency: "bestEffort",
	}
	if end < len(entries) {
		next := entries[end-1].ID
		page.NextCursor = &next
	}
	return page, nil
}

func reference(provider, authority, typ, id string) resourcev2.ResourceReference {
	return resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: provider, Authority: authority, Type: typ, Scope: []resourcev2.ScopeEntry{}, ID: id,
	}}
}

// incarnation is the entry's incarnation in references. The host offers
// actions, delete and a shell only on an object that has one, so a kind with
// nothing native to tell a recreated object by uses the ID. A guest whose
// config was never read has none: it is not known which guest it is.
func (k *kind) incarnation(e proxmox.Entry) *string {
	switch {
	case e.Incarnation != "":
		return &e.Incarnation
	case k.guestType != "":
		return nil
	default:
		return &e.ID
	}
}

// sameIncarnation says whether an object of incarnation got is the one a
// request meant; a request that names none means whichever has the ID.
func sameIncarnation(requested, got *string) bool {
	return requested == nil || got != nil && *requested == *got
}

// revision names the state of a native entry. Proxmox has none of its own, so
// it is a digest of the entry without refsField and keysField, which the plugin adds. The
// usage of a running guest changes it at each poll; that of a stopped one, the
// only kind that can be deleted, is constant.
func revision(raw json.RawMessage) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", err
	}
	delete(fields, refsField)
	delete(fields, keysField)
	native, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(native)
	return hex.EncodeToString(sum[:16]), nil
}

// expectRevision refuses a write that was meant for another state of the
// object than the one read now. A nil expected means any.
func (k *kind) expectRevision(expected *string, id string, raw json.RawMessage) error {
	if expected == nil {
		return nil
	}
	current, err := revision(raw)
	if err != nil {
		return err
	}
	if current != *expected {
		return k.changed(id)
	}
	return nil
}

func (k *kind) changed(id string) error {
	return &resourcev2.ResourceOperationError{
		Code: "CONFLICT", Title: "Changed",
		Message: "The " + k.noun + " " + id + " changed since it was read. Nothing was done.",
	}
}

// record wraps a native entry, keeping its integers exact. The reference
// gets the entry's own incarnation, whatever the request named. The host
// deletes only an object that has a revision, so the kinds with writes do.
func (k *kind) record(ref resourcev2.ResourceReference, e proxmox.Entry) (resourcev2.Record, error) {
	ref.Incarnation = k.incarnation(e)
	body, err := resourcev2.JSONToValue(e.Raw)
	if err != nil {
		return resourcev2.Record{}, &resourcev2.ResourceOperationError{
			Err: err, Code: "PROVIDER_ERROR", Title: "Unreadable Proxmox object",
			Message: "The Proxmox API returned an object that is not a JSON object: " + e.ID + ".",
		}
	}
	rec := resourcev2.Record{
		Reference:      ref,
		Body:           body,
		Representation: nativeRepresentation(),
		Coverage:       resourcev2.Coverage{Kind: "complete"},
		Derived:        e.Derived,
	}
	if k.writes != nil {
		current, err := revision(e.Raw)
		if err != nil {
			return resourcev2.Record{}, err
		}
		rec.SourceRevision = &current
	}
	return rec, nil
}

func (k *kind) notFound(id string) error {
	return &resourcev2.ResourceOperationError{
		Code:    "NOT_FOUND",
		Title:   "Not found",
		Message: "No " + k.noun + " with ID " + id + " exists in this cluster.",
	}
}

// replaced refuses a request for an object whose ID another one has now.
func (k *kind) replaced(id string) *resourcev2.ResourceOperationError {
	return &resourcev2.ResourceOperationError{
		Code:    "CONFLICT",
		Title:   "Replaced",
		Message: "The " + k.noun + " " + id + " was replaced by another one with the same ID. Nothing was done.",
	}
}

// ClassifyError maps Proxmox API failures to structured errors.
func (k *kind) ClassifyError(err error) error {
	var opErr *resourcev2.ResourceOperationError
	if errors.As(err, &opErr) {
		return err
	}
	var (
		cephErr     *proxmox.CephUnavailableError
		writeErr    *writeError
		apiErr      *proxmox.APIError
		taskErr     *proxmox.TaskError
		notFoundErr *proxmox.GuestNotFoundError
		replacedErr *proxmox.GuestReplacedError
	)
	isWrite := errors.As(err, &writeErr)
	switch {
	case errors.As(err, &notFoundErr):
		notFound := k.notFound(notFoundErr.ID).(*resourcev2.ResourceOperationError)
		notFound.Err = err
		return notFound
	case errors.As(err, &replacedErr):
		replaced := k.replaced(replacedErr.ID)
		replaced.Err = err
		return replaced
	case isWrite && proxmox.IsStatus(err, http.StatusForbidden):
		suggestion := "Grant the token PVEVMAdmin on /vms (or the guest's path)."
		if writeErr.privilege == privAudit {
			suggestion = "Grant the token PVEAuditor on /vms (or the guest's path)."
		}
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "FORBIDDEN", Title: "Forbidden",
			Message:     "The Proxmox API token lacks the " + writeErr.privilege + " privilege needed to " + writeErr.what + ".",
			Suggestions: []string{suggestion},
		}
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest:
		message := invalidMessage(apiErr)
		if apiErr.NotRun {
			message += ". Nothing was saved."
		}
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "INVALID_INPUT", Title: "Rejected by Proxmox",
			Message: message, Fields: invalidFields(apiErr),
		}
	case errors.As(err, &taskErr):
		// Proxmox VE ran the task, and it ended with an error. A task that ran
		// may have done a part of its work (a destroy, a migration, a clone, a
		// rollback), and nothing tells how much: no class of a refusal, which
		// Omniview takes for proof that nothing was written, ever stands for it.
		// Omniview 0.37 has no class for "failed, may have done a part" of an
		// action (PARTIAL_RESULT is read so only in a stream of events), so it
		// says that the outcome is not known; the words say what Proxmox VE
		// said and that what the task did stays.
		what := "The Proxmox task"
		if isWrite {
			what = "The task to " + writeErr.what
		}
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "PROVIDER_ERROR", Title: "Task failed",
			Message: what + " ended with an error: " + strings.TrimSuffix(strings.TrimSpace(taskErr.ExitStatus), ".") +
				". What the task did before the error stays; read the object again before another try.",
		}
	case proxmox.IsStatus(err, http.StatusUnauthorized):
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "UNAUTHORIZED", Title: "Unauthorized",
			Message: "The Proxmox API token was rejected.",
		}
	case isWrite && proxmox.WriteNotRun(err) && errors.As(err, &apiErr):
		reason, _, _ := strings.Cut(strings.TrimSpace(apiErr.Reason), "\n")
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "CONFLICT", Title: "Refused by Proxmox",
			Message: "Proxmox VE did not " + writeErr.what + ": " + strings.TrimSuffix(reason, ".") + ". Nothing was changed.",
		}
	case isWrite && errors.As(err, &apiErr) && apiErr.Kind == proxmox.TaskWrite:
		// No answer of Proxmox's own came: the task may have started.
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "PROVIDER_ERROR", Title: "Result not known",
			Message: "Whether Proxmox VE did " + writeErr.what + " is not known: " + proxmoxSaid(err) + " Read the object again before another try.",
		}
	case proxmox.IsStatus(err, http.StatusForbidden):
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "FORBIDDEN", Title: "Forbidden",
			Message:     "The Proxmox API token lacks permission to read " + k.noun + " objects.",
			Suggestions: []string{"Grant the token PVEAuditor on /."},
		}
	case proxmox.IsBusy(err):
		message := "Requests to the Proxmox API are still waiting for an answer; this one was not sent."
		if isWrite {
			message = "Proxmox VE was not asked to " + writeErr.what + ": requests to its API are still waiting for an answer. Nothing was changed."
		}
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "UNAVAILABLE", Title: "Proxmox API busy", Message: message,
			Suggestions: []string{"Try again in a moment."},
		}
	case isWrite && proxmox.WriteNotRun(err) && !errors.As(err, &apiErr):
		// No connection could be made: nothing of the request was sent.
		_, class, _ := proxmox.ClassifyError(err)
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "UNAVAILABLE", Title: "Proxmox API not reached",
			Message: "Proxmox VE was not asked to " + writeErr.what + ": no connection to its API could be made (" + class + "). Nothing was changed.",
		}
	case errors.As(err, &cephErr) && cephErr.NoAnswer():
		// Not Ceph's word: no node said anything. Retryable, like a busy API.
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "UNAVAILABLE", Title: "Ceph not answered yet",
			Message:     "No Proxmox node has answered a Ceph read yet. That says nothing of Ceph itself.",
			Suggestions: []string{"Try again in a moment."},
		}
	case errors.As(err, &cephErr):
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "UNAVAILABLE", Title: "Ceph unavailable", Message: err.Error(),
			Suggestions: []string{
				"Ceph must be installed and initialised (pveceph install, pveceph init) on an online node, with its monitors in quorum.",
				"A cluster without Ceph can ignore the Ceph section.",
			},
		}
	default:
		return &resourcev2.ResourceOperationError{
			Err: err, Code: "PROVIDER_ERROR", Title: "Proxmox API error", Message: err.Error(),
		}
	}
}

// invalidMessage renders a 400 response as one line: Proxmox's reason, first
// line only. The per-parameter errors go to invalidFields.
func invalidMessage(e *proxmox.APIError) string {
	reason, _, _ := strings.Cut(strings.TrimSpace(e.Reason), "\n")
	return "Proxmox rejected the request (" + strings.TrimSuffix(strings.TrimSpace(reason), ".") + ")"
}

// Bounds of ResourceOperationError.Fields.
const (
	maxErrorFields     = 32
	maxErrorFieldKey   = 256
	maxErrorFieldValue = 200
)

// invalidFields maps each Proxmox parameter error to a JSON Pointer into the
// action params, sorted by parameter, within the bounds of the wire.
func invalidFields(e *proxmox.APIError) map[string]string {
	keys := make([]string, 0, len(e.Errors))
	for k := range e.Errors {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	fields := map[string]string{}
	for _, k := range keys {
		if len(fields) == maxErrorFields {
			break
		}
		pointer := "/" + escapePointer(k)
		reason := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.ReplaceAll(e.Errors[k], ";", ","))
		reason = strings.Join(strings.Fields(reason), " ")
		if reason == "" || len(pointer) > maxErrorFieldKey || !utf8.ValidString(pointer) {
			continue
		}
		fields[pointer] = cutUTF8(strings.ToValidUTF8(reason, ""), maxErrorFieldValue)
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

// cutUTF8 cuts s to at most n bytes on a rune boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
