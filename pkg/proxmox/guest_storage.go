package proxmox

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
)

// guestConfigTTL is how long a guest's details are reused before its
// config is read again. Proxmox has no bulk config endpoint and no change
// feed, so each refresh is one request per guest; disk changes show up
// within this interval, migrations at once.
const guestConfigTTL = time.Minute

// configReadConcurrency bounds parallel guest config reads.
const configReadConcurrency = 4

// volumeKey matches the guest config keys that hold a volume: QEMU disks,
// CD-ROM drives, EFI and TPM state, LXC root and mount points, and detached
// (unused) disks.
var volumeKey = regexp.MustCompile(`^(ide|sata|scsi|virtio|mp|unused)\d+$|^(efidisk0|tpmstate0|rootfs)$`)

// Guest identifies a QEMU or LXC guest for GuestDetails.
type Guest struct {
	// ID is the cluster resource ID, qemu/100 or lxc/200.
	ID   string
	Node string
}

// GuestDetail is what a guest's config says beyond its /cluster/resources
// entry.
type GuestDetail struct {
	// Storage holds the storage IDs (storage.cfg names, such as local-lvm)
	// with the guest's volumes.
	Storage []string
	// Incarnation is the guest's guestIncarnation.
	Incarnation string
	// OnBoot is the guest's onboot option: start it when its node boots.
	OnBoot bool
	// Digest is the digest of the guest's configuration file, which changes
	// with every change of it, a snapshot included.
	Digest string
	// Created is when the guest was made (the ctime of its config's meta,
	// which Proxmox VE 8 and later write); 0 when the config does not say.
	Created int64
}

type cachedGuest struct {
	node   string
	detail GuestDetail
	readAt time.Time
}

// guestDetailCache keeps each guest's details between config reads.
type guestDetailCache struct {
	// reading is held through a round of config reads, so that lists at the
	// same time read each config once.
	reading sync.Mutex
	// mu guards the fields below and is never held during a request.
	mu     sync.Mutex
	guests map[string]cachedGuest
	// expired counts ExpireGuest calls, for a round to notice one.
	expired int
}

// GuestDetails returns each guest's details, keyed by guest ID. It reads a
// guest's config when it has none cached, the guest moved to another node,
// or the cached one is older than guestConfigTTL. A guest whose config
// cannot be read keeps its previous result, or is absent from the map when
// there is none. Cached guests of the listed types (qemu, lxc) that are not
// in guests are forgotten.
func (c *Client) GuestDetails(ctx context.Context, guests []Guest) map[string]GuestDetail {
	ctx, span := Tracer().Start(ctx, "proxmox.guest_storage")
	defer span.End()
	lockStart := time.Now()
	c.storage.reading.Lock()
	lockWait := time.Since(lockStart)
	defer c.storage.reading.Unlock()

	now := time.Now()
	var stale []Guest
	c.storage.mu.Lock()
	if c.storage.guests == nil {
		c.storage.guests = map[string]cachedGuest{}
	}
	expired := c.storage.expired
	for _, g := range guests {
		cached, ok := c.storage.guests[g.ID]
		if !ok || cached.node != g.Node || now.Sub(cached.readAt) >= guestConfigTTL {
			stale = append(stale, g)
		}
	}
	c.storage.mu.Unlock()

	misses, hits := len(stale), len(guests)-len(stale)
	span.SetAttributes(
		attribute.String("proxmox.cluster_id", c.ClusterID),
		attribute.Int("guests", len(guests)),
		attribute.Int("cache_hits", hits),
		attribute.Int("cache_misses", misses),
		attribute.Int64("lock_wait_ms", durationMs(lockWait)),
	)

	read := make([]*cachedGuest, len(stale))
	sem := make(chan struct{}, configReadConcurrency)
	var wg sync.WaitGroup
	for i, g := range stale {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			config, digest, err := c.GuestConfig(ctx, GuestRef{ID: g.ID, Node: g.Node})
			if err == nil {
				read[i] = &cachedGuest{node: g.Node, readAt: now, detail: GuestDetail{
					Storage: configStorage(config), Incarnation: guestIncarnation(g.ID, config),
					OnBoot: configFlag(config, "onboot"), Digest: digest, Created: configCreated(config),
				}}
				return
			}
			// The guest keeps its previous result (or none); a failed config
			// read is tolerated.
			pkgLogger().Debugw(ctx, "proxmox guest config read failed",
				append([]any{"cluster_id", c.ClusterID, "node", g.Node}, classFields(err)...)...)
		}()
	}
	wg.Wait()

	c.storage.mu.Lock()
	defer c.storage.mu.Unlock()
	for i, g := range stale {
		if read[i] == nil {
			continue
		}
		if c.storage.expired != expired {
			// A guest was expired meanwhile, maybe after this read of it.
			read[i].readAt = time.Time{}
		}
		c.storage.guests[g.ID] = *read[i]
	}

	out := make(map[string]GuestDetail, len(guests))
	listed := map[string]bool{}
	for _, g := range guests {
		typ, _, _ := strings.Cut(g.ID, "/")
		listed[typ] = true
		if cached, ok := c.storage.guests[g.ID]; ok {
			out[g.ID] = cached.detail
		}
	}
	for id := range c.storage.guests {
		typ, _, _ := strings.Cut(id, "/")
		if _, ok := out[id]; !ok && listed[typ] {
			delete(c.storage.guests, id)
		}
	}
	return out
}

// guestIncarnation tells a guest from an earlier one with the same ID by the
// SMBIOS UUID in its config, which Proxmox generates for every new or cloned
// VM and keeps through migrations, rollbacks and config changes. A container,
// and a VM without a UUID, has the uid that Proxmox VE 9 puts in the config's
// meta. One without either has the ID, so a recreated one counts as the same
// guest.
func guestIncarnation(id string, config map[string]any) string {
	if uuid := configOption(config, "smbios1", "uuid"); uuid != "" {
		return strings.ToLower(uuid)
	}
	if uid := configOption(config, "meta", "uid"); uid != "" {
		return uid
	}
	return id
}

// configCreated is the ctime of the config's meta, or 0.
func configCreated(config map[string]any) int64 {
	ctime, err := strconv.ParseInt(configOption(config, "meta", "ctime"), 10, 64)
	if err != nil {
		return 0
	}
	return ctime
}

// configFlag reads a boolean option of a config, which Proxmox gives as 1 or 0.
func configFlag(config map[string]any, key string) bool {
	switch v := config[key].(type) {
	case json.Number:
		return v.String() == "1"
	case float64:
		return v == 1
	case string:
		return v == "1"
	case bool:
		return v
	}
	return false
}

// configOption returns an option of a config value such as
// `ctime=1700000000,uid=abc`, or "".
func configOption(config map[string]any, key, option string) string {
	value, _ := config[key].(string)
	for pair := range strings.SplitSeq(value, ",") {
		if found, ok := strings.CutPrefix(pair, option+"="); ok {
			return found
		}
	}
	return ""
}

// GuestReplacedError is a guest whose ID now belongs to another guest than
// the one meant.
type GuestReplacedError struct {
	ID string
}

func (e *GuestReplacedError) Error() string {
	return "guest " + e.ID + " was replaced by another guest with the same ID"
}

// ExpireGuest makes the next GuestDetails read the guest's config again. Use
// it when another guest may have the ID by now.
func (c *Client) ExpireGuest(id string) {
	c.storage.mu.Lock()
	defer c.storage.mu.Unlock()
	c.storage.expired++
	if cached, ok := c.storage.guests[id]; ok {
		cached.readAt = time.Time{}
		c.storage.guests[id] = cached
	}
}

// VerifyGuest reads the guest's config and fails with a *GuestReplacedError
// when it is not the guest of this incarnation. The guest is then expired,
// so that the next list shows the new one.
func (c *Client) VerifyGuest(ctx context.Context, g GuestRef, incarnation string) error {
	config, _, err := c.GuestConfig(ctx, g)
	if err != nil {
		return err
	}
	if guestIncarnation(g.ID, config) == incarnation {
		return nil
	}
	c.ExpireGuest(g.ID)
	return &GuestReplacedError{ID: g.ID}
}

// configStorage returns the sorted, distinct storage IDs the volumes of a
// guest config are on.
func configStorage(config map[string]any) []string {
	storage := []string{}
	for key, value := range config {
		s, ok := value.(string)
		if !ok || !volumeKey.MatchString(key) {
			continue
		}
		if id := volumeStorage(s); id != "" && !slices.Contains(storage, id) {
			storage = append(storage, id)
		}
	}
	slices.Sort(storage)
	return storage
}

// volumeStorage returns the storage ID of a config volume value such as
// `local-lvm:vm-100-disk-0,size=32G` or `local:iso/debian.iso,media=cdrom`.
// Values without a storage volume return "": an empty CD-ROM (`none`,
// `cdrom`), a passed-through device or a bind mount (`/dev/...`, `/mnt/...`).
func volumeStorage(value string) string {
	volume, _, _ := strings.Cut(value, ",")
	if strings.HasPrefix(volume, "/") {
		return ""
	}
	storage, _, ok := strings.Cut(volume, ":")
	if !ok {
		return ""
	}
	return storage
}
