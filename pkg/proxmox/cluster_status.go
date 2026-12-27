package proxmox

import (
	"context"
	"net/http"
)

// ClusterNode is one node entry of GET /cluster/status.
type ClusterNode struct {
	Name string `json:"name"`
	// IP is the address Proxmox VE resolved the node name to, which is the
	// cluster network (corosync) address. The Omniview machine may not reach it.
	IP string `json:"ip"`
	// Local is 1 for the node that answered the request.
	Local int `json:"local"`
	// Online is 1 while the node is part of the quorate cluster.
	Online int `json:"online"`
}

// ClusterStatus lists the nodes of GET /cluster/status, which needs
// Sys.Audit on /. A standalone node lists itself.
func (c *Client) ClusterStatus(ctx context.Context) ([]ClusterNode, error) {
	var raw []struct {
		Type string `json:"type"`
		ClusterNode
	}
	if err := c.get(ctx, "/cluster/status", nil, &raw); err != nil {
		return nil, err
	}
	nodes := make([]ClusterNode, 0, len(raw))
	for _, e := range raw {
		if e.Type == "node" && e.Name != "" {
			nodes = append(nodes, e.ClusterNode)
		}
	}
	return nodes, nil
}

// IsForbidden reports whether err is the API's refusal for a missing privilege.
func IsForbidden(err error) bool { return IsStatus(err, http.StatusForbidden) }

// APIHost is the host name or address of the API URL, without the port.
func (c *Client) APIHost() string { return c.base.Hostname() }
