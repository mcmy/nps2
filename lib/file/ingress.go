package file

import (
	"strconv"

	"github.com/mcmy/nps2/lib/rate"
)

func clientBudget(c *Client, local bool) []rate.Budget {
	if c == nil {
		return nil
	}
	if local {
		return []rate.Budget{c.LocalIngressBudget()}
	}
	c.RLock()
	defer c.RUnlock()
	if bps := c.Rate.Limit(); bps > 0 {
		return []rate.Budget{{Key: "client/" + strconv.Itoa(c.Id), BytesPerSecond: bps}}
	}
	return nil
}

// LocalIngressBudget is shared by the NPS ingress paths for this client.
func (c *Client) LocalIngressBudget() rate.Budget {
	c.Lock()
	defer c.Unlock()
	return c.localIngressLocked().Budget()
}

func (c *Client) localIngressLocked() *rate.LiveBudget {
	if c.ingress == nil {
		c.ingress = new(rate.LiveBudget)
		c.ingress.SetLimit(c.Rate.Limit())
	}
	return c.ingress
}

func (c *Client) SetRateLimit(kib int) {
	c.Lock()
	defer c.Unlock()
	c.RateLimit = kib
	bps := int64(max(0, kib)) * 1024
	if c.Rate == nil {
		c.Rate = rate.NewRate(bps)
	} else if c.Rate.Limit() != bps {
		c.Rate.ResetLimit(bps)
	}
	c.Rate.Start()
	if c.ingress != nil {
		c.ingress.SetLimit(bps)
	}
}

func appendBudget(b []rate.Budget, scope string, id int, dir string, bps int64) []rate.Budget {
	if bps <= 0 {
		return b
	}
	return append(b, rate.Budget{Key: scope + "/" + strconv.Itoa(id) + "/" + dir, BytesPerSecond: bps})
}

func (h *Host) IngressPolicy(dir string) []rate.Budget { return h.ingressPolicy(dir, false) }

func (h *Host) LocalIngressPolicy(dir string) []rate.Budget { return h.ingressPolicy(dir, true) }

func (h *Host) ingressPolicy(dir string, local bool) []rate.Budget {
	h.RLock()
	defer h.RUnlock()
	return appendBudget(clientBudget(h.Client, local), "host", h.Id, dir, int64(h.RateLimit)*1024)
}

func (t *Tunnel) IngressPolicy(dir string) []rate.Budget { return t.ingressPolicy(dir, false) }

func (t *Tunnel) LocalIngressPolicy(dir string) []rate.Budget { return t.ingressPolicy(dir, true) }

func (t *Tunnel) ingressPolicy(dir string, local bool) []rate.Budget {
	if t == nil {
		return nil
	}
	if t.ingressHost != nil {
		return t.ingressHost.ingressPolicy(dir, local)
	}
	t.RLock()
	defer t.RUnlock()
	return appendBudget(clientBudget(t.Client, local), "task", t.Id, dir, int64(t.RateLimit)*1024)
}

// ClientLinkIngress is the fixed policy for the NPCs on a listener lease.
// The target argument is retained for callers. NPS applies both clients' live
// rate limits at the relay.
func (t *Tunnel) ClientLinkIngress(_ *Client) []rate.Budget {
	return appendBudget(nil, "link", t.Id, "shared", int64(t.LinkRateLimit)*1024)
}
