//go:build !windows

// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package tunnelctl

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 假 tunneld：一行 JSON 进、一行 JSON 出；验证客户端协议与错误传播。
func fakeDaemon(t *testing.T) (string, <-chan Request) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "t.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	reqs := make(chan Request, 4)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var r Request
				if json.NewDecoder(bufio.NewReader(c)).Decode(&r) != nil {
					return
				}
				reqs <- r
				var resp Response
				switch r.Op {
				case OpStart:
					if r.PrivateKey == "" {
						resp = Response{Error: "privateKey missing"}
					} else {
						resp = Response{OK: true}
					}
				case OpStatus:
					st, _ := json.Marshal(Status{State: "connected", Region: "德国", HandshakeAgeSec: 3})
					resp = Response{OK: true, Status: st}
				default:
					resp = Response{OK: true}
				}
				b, _ := json.Marshal(resp)
				_, _ = c.Write(append(b, '\n'))
			}(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); os.Remove(sock) })
	return sock, reqs
}

func TestCallStartAndStatus(t *testing.T) {
	sock, reqs := fakeDaemon(t)
	if err := Start(sock, `{"obfs":true}`, "AAA="); err != nil {
		t.Fatal(err)
	}
	r := <-reqs
	if r.Op != OpStart || string(r.Config) != `{"obfs":true}` || r.PrivateKey != "AAA=" {
		t.Fatalf("request: %+v", r)
	}
	st, err := QueryStatus(sock)
	if err != nil || st.State != "connected" || st.Region != "德国" || st.HandshakeAgeSec != 3 {
		t.Fatalf("status: %+v %v", st, err)
	}
	<-reqs
}

func TestCallErrorAndUnreachable(t *testing.T) {
	sock, _ := fakeDaemon(t)
	if err := Start(sock, `{}`, ""); err == nil || err.Error() != "privateKey missing" {
		t.Fatalf("server error must propagate: %v", err)
	}
	_, err := Call(filepath.Join(t.TempDir(), "missing.sock"), Request{Op: OpStatus}, time.Second)
	if err == nil {
		t.Fatal("unreachable socket must error")
	}
}
