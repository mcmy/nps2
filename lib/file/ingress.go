package file

import (
	"github.com/mcmy/nps2/lib/rate"
	"strconv"
)

func clientBudget(c *Client) []rate.Budget {
	if c == nil {
		return nil
	}
	c.RLock()
	defer c.RUnlock()
	if bps := c.Rate.Limit(); bps > 0 {
		return []rate.Budget{{Key: "client/" + strconv.Itoa(c.Id), BytesPerSecond: bps}}
	}
	return nil
}

func appendBudget(b []rate.Budget, scope string, id int, dir string, bps int64) []rate.Budget {
	if bps <= 0 {
		return b
	}
	return append(b, rate.Budget{Key: scope + "/" + strconv.Itoa(id) + "/" + dir, BytesPerSecond: bps})
}

func (h *Host) IngressPolicy(dir string) []rate.Budget {
	h.RLock()
	defer h.RUnlock()
	return appendBudget(clientBudget(h.Client), "host", h.Id, dir, int64(h.RateLimit)*1024)
}

func (t *Tunnel) IngressPolicy(dir string) []rate.Budget {
	if t == nil {
		return nil
	}
	if t.ingressHost != nil {
		return t.ingressHost.IngressPolicy(dir)
	}
	t.RLock()
	defer t.RUnlock()
	return appendBudget(clientBudget(t.Client), "task", t.Id, dir, int64(t.RateLimit)*1024)
}

func (t *Tunnel) ClientLinkIngress(target *Client) []rate.Budget {
	b := clientBudget(t.Client)
	if target != nil && target.Id != t.Client.Id {
		b = append(b, clientBudget(target)...)
	}
	return appendBudget(b, "link", t.Id, "shared", int64(t.LinkRateLimit)*1024)
}
