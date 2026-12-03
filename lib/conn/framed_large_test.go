package conn

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestFramedDatagramBoundaries(t *testing.T) {
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	_ = left.SetDeadline(time.Now().Add(5 * time.Second))
	_ = right.SetDeadline(time.Now().Add(5 * time.Second))
	writer, reader := WrapFramed(left), WrapFramed(right)
	maximum := bytes.Repeat([]byte{0x5a}, MaxFramePayload)
	if n, err := writer.Write(make([]byte, MaxFramePayload+1)); n != 0 || !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized write = %d, %v", n, err)
	}
	done := make(chan error, 1)
	go func() {
		for _, packet := range [][]byte{maximum, maximum, nil, []byte("next")} {
			if _, err := writer.Write(packet); err != nil {
				done <- err
				return
			}
		}
		_, err := left.Write([]byte{0, 4, 'a', 'b'})
		left.Close()
		done <- err
	}()
	buf := make([]byte, MaxFramePayload)
	if n, err := reader.Read(buf[:1672]); n != 0 || !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("undersized read = %d, %v", n, err)
	}
	for _, want := range [][]byte{maximum, nil, []byte("next")} {
		n, err := reader.Read(buf)
		if err != nil || !bytes.Equal(buf[:n], want) {
			t.Fatalf("read = %d, %v; want %d bytes", n, err, len(want))
		}
	}
	if n, err := reader.Read(buf); n != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("incomplete frame = %d, %v", n, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCopyWaitGroupLargeDatagrams(t *testing.T) {
	tunnel, a := net.Pipe()
	backend, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	_ = b.SetDeadline(time.Now().Add(5 * time.Second))
	done := make(chan struct{})
	go func() {
		defer close(done)
		CopyWaitGroup(tunnel, WrapFramed(backend), false, false, nil, nil, false, 0, nil, nil, false, true)
	}()
	src, dst := WrapFramed(a), WrapFramed(b)
	buf := make([]byte, MaxFramePayload)
	for range 2 {
		for _, size := range []int{0, 1672, 1673, 4096, 32769, 65507} {
			want := bytes.Repeat([]byte{byte(size)}, size)
			if _, err := src.Write(want); err != nil {
				t.Fatal(err)
			}
			n, err := dst.Read(buf)
			if err != nil || !bytes.Equal(buf[:n], want) {
				t.Fatalf("read = %d, %v; want %d bytes", n, err, size)
			}
		}
		src, dst = dst, src
	}
	a.Close()
	b.Close()
	<-done
}
