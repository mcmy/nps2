package conn

import (
	"errors"
	"github.com/mcmy/nps2/lib/common"
	"github.com/mcmy/nps2/lib/rate"
	"io"
	"net"
	"time"
)

// Secret visitors opt in to a policy reply. Older servers always reply ACK.
func WriteIngressACK(c net.Conn, timeout time.Duration, policy []rate.Budget) error {
	if len(policy) == 0 {
		return WriteACK(c, timeout)
	}
	_ = c.SetWriteDeadline(time.Now().Add(timeout))
	defer c.SetWriteDeadline(time.Time{})
	_, err := NewConn(c).SendInfo(policy, "RAT")
	return err
}

func ReadIngressACK(c net.Conn, timeout time.Duration) ([]rate.Budget, error) {
	_ = c.SetReadDeadline(time.Now().Add(timeout))
	defer c.SetReadDeadline(time.Time{})
	var flag [3]byte
	if _, err := io.ReadFull(c, flag[:]); err != nil {
		return nil, err
	}
	switch string(flag[:]) {
	case common.CONN_ACK:
		return nil, nil
	case "RAT":
		var p []rate.Budget
		err := NewConn(c).getInfo(&p)
		return p, err
	default:
		return nil, errors.New("invalid secret acknowledgement")
	}
}
