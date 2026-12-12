//go:build !windows

// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package tunnelctl

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

// DefaultSocket systemd RuntimeDirectory 下的控制 socket（root:tailcoop 0660）。
const DefaultSocket = "/run/tailcoop/tunneld.sock"

// Call 发一条请求读一条响应。
func Call(socket string, req Request, timeout time.Duration) (Response, error) {
	conn, err := net.DialTimeout("unix", socket, timeout)
	if err != nil {
		return Response{}, fmt.Errorf("tunneld 不可达（%s）：%w", socket, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	line, _ := json.Marshal(req)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return Response{}, err
	}
	r := bufio.NewReader(conn)
	var resp Response
	if err := json.NewDecoder(r).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("tunneld 响应无效：%w", err)
	}
	if !resp.OK {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

func Start(socket string, cfgJSON, privB64 string) error {
	_, err := Call(socket, Request{Op: OpStart, Config: json.RawMessage(cfgJSON), PrivateKey: privB64}, 20*time.Second)
	return err
}
func Stop(socket string) error {
	_, err := Call(socket, Request{Op: OpStop}, 20*time.Second)
	return err
}
func QueryStatus(socket string) (*Status, error) {
	resp, err := Call(socket, Request{Op: OpStatus}, 10*time.Second)
	if err != nil {
		return nil, err
	}
	var st Status
	if len(resp.Status) > 0 {
		if err := json.Unmarshal(resp.Status, &st); err != nil {
			return nil, err
		}
	}
	return &st, nil
}

// PipeReachable 非 Windows 宿主无命名管道（WG 托盘路径仅 Windows 使用）。
func PipeReachable(string) bool { return false }
