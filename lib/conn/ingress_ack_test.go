package conn

import (
	"github.com/mcmy/nps2/lib/rate"
	"io"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestIngressACKPreservesFirstPayload(t *testing.T) {
	for _, policy := range [][]rate.Budget{nil, {{Key: "test", BytesPerSecond: 307200}}} {
		a, b := net.Pipe()
		go func() {
			defer a.Close()
			if err := WriteIngressACK(a, time.Second, policy); err == nil {
				_, _ = a.Write([]byte("xyz"))
			}
		}()
		got, err := ReadIngressACK(b, time.Second)
		if err != nil || !reflect.DeepEqual(got, policy) {
			t.Fatalf("policy: %v %v", got, err)
		}
		payload, err := io.ReadAll(b)
		b.Close()
		if err != nil || string(payload) != "xyz" {
			t.Fatalf("payload: %q %v", payload, err)
		}
	}
}
