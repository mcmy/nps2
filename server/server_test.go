package server

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/mcmy/nps2/lib/file"
	"github.com/mcmy/nps2/server/proxy"
)

func TestAddTaskReturnsRealListenFailure(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	task := testTCPTask(910001, port)

	if err := AddTask(task); err == nil {
		t.Fatal("AddTask() succeeded with an occupied port")
	}
	if _, ok := RunList.Load(task.Id); ok {
		t.Fatal("failed task was left in RunList")
	}
}

func TestAddTaskBindsBeforeReturning(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	task := testTCPTask(910002, port)

	if err := AddTask(task); err != nil {
		t.Fatalf("AddTask() error = %v", err)
	}
	raw, ok := RunList.Load(task.Id)
	if !ok {
		t.Fatal("successful task missing from RunList")
	}
	service := raw.(proxy.Service)
	t.Cleanup(func() {
		_ = service.Close()
		RunList.Delete(task.Id)
	})

	second, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil {
		_ = second.Close()
		t.Fatalf("port %d was not bound before AddTask() returned", port)
	}

	if err := service.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		listener, listenErr := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if listenErr == nil {
			_ = listener.Close()
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("port %d was not released", port)
}

func testTCPTask(id, port int) *file.Tunnel {
	return &file.Tunnel{
		Id:       id,
		Port:     port,
		ServerIp: "127.0.0.1",
		Mode:     "tcp",
		Status:   true,
		Client:   &file.Client{Id: 1, Flow: &file.Flow{}},
		Flow:     &file.Flow{},
		Target:   &file.Target{TargetStr: "127.0.0.1:1"},
	}
}
