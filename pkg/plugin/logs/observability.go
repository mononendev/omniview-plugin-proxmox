package logs

import (
	"fmt"
	"net/http"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"

	"github.com/mononendev/omniview-plugin-proxmox/pkg/proxmox"
)

// logger returns the plugin logger the SDK installs in NewPlugin.
func logger() logging.Logger { return logging.Default().Named("proxmox.logs") }

// describeClass names a failure for text shown to the user without the error
// text, which comes from the Proxmox API.
func describeClass(err error) string {
	_, class, status := proxmox.ClassifyError(err)
	if status > 0 {
		return fmt.Sprintf("%s, HTTP %d", class, status)
	}
	return class
}

// errFields classifies err for a log line; it never carries the error text,
// which may come from the Proxmox API.
func errFields(err error) []any {
	outcome, class, status := proxmox.ClassifyError(err)
	kv := []any{"outcome", outcome, "error_class", class}
	if status > 0 {
		kv = append(kv, "http_response_status_code", status)
	}
	return kv
}

// permanent reports errors that retrying will not fix.
func permanent(err error) bool {
	return proxmox.IsStatus(err, http.StatusForbidden) || proxmox.IsStatus(err, http.StatusUnauthorized) ||
		proxmox.IsStatus(err, http.StatusNotFound) || proxmox.IsStatus(err, http.StatusBadRequest)
}

// classified turns a permanent Proxmox failure into the error class the SDK
// does not retry; the message is public-safe text, never the API's own.
func classified(err error, message string) error {
	code := "INVALID_REQUEST"
	switch {
	case proxmox.IsStatus(err, http.StatusUnauthorized):
		code = "UNAUTHORIZED"
	case proxmox.IsStatus(err, http.StatusForbidden):
		code = "FORBIDDEN"
	case proxmox.IsStatus(err, http.StatusNotFound):
		code = "NOT_FOUND"
	}
	return resourcev2.NewError(code, message)
}
