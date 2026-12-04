package main

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// TestListenWithRetryWaitsOnAddrInUse 反证「端口被占就退出」这个旧行为：
// 端口被占时必须一直重试到 ctx 取消，并以 http.ErrServerClosed 结束
// （上层据此不 log.Fatal）。旧代码在这里会直接把整个进程 os.Exit(1)。
//
// 2026-12：上游把监听改成「先 net.Listen 再 srv.Serve(ln)」，
// 本仓库补丁 0001 的重试因此从 ListenAndServe 挪到 net.Listen ——
// 签名变成 listenWithRetry(ctx, addr) (net.Listener, error)。
func TestListenWithRetryWaitsOnAddrInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占位监听失败: %v", err)
	}
	defer ln.Close()

	addr := ln.Addr().String()
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()

	start := time.Now()
	got, err := listenWithRetry(ctx, addr)
	elapsed := time.Since(start)

	if err != http.ErrServerClosed {
		t.Fatalf("端口被占时应持续重试到 ctx 取消并返回 ErrServerClosed，实际 %v", err)
	}
	if got != nil {
		t.Fatalf("ctx 取消时不应拿到监听句柄，实际 %v", got)
	}
	if elapsed < 2*time.Second {
		t.Fatalf("提前退出，只坚持了 %v（应至少撑到 ctx 的 2.5s）", elapsed)
	}
}

// TestListenWithRetryBindsAfterRelease 端口释放后必须在一轮退避内接管，
// 这是「daemon 抢先手、App 关掉后立刻恢复」的判据。
func TestListenWithRetryBindsAfterRelease(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占位监听失败: %v", err)
	}
	addr := ln.Addr().String()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	gotc := make(chan net.Listener, 1)
	errc := make(chan error, 1)
	go func() {
		l, e := listenWithRetry(ctx, addr)
		if e != nil {
			errc <- e
			return
		}
		gotc <- l
	}()

	time.Sleep(1500 * time.Millisecond) // 先撞至少一次 EADDRINUSE
	ln.Close()                          // 释放端口

	select {
	case e := <-errc:
		t.Fatalf("端口释放后应接管成功，实际返回错误 %v", e)
	case l := <-gotc:
		c, derr := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if derr != nil {
			l.Close()
			t.Fatalf("拿到监听句柄但连不上 %s: %v", addr, derr)
		}
		c.Close()
		l.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("端口释放后 5 秒内仍未接管")
	}
}
