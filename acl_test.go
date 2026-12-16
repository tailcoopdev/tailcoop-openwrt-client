// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// acl_test.go — 页面调用的每个 rpc 命令，都必须在本应用的 rpcd 权限清单（ACL）里。rpcd 对没有
// 授权的命令只答「Permission denied」，页面拿到的是什么取决于各处怎么显示：0.1.3 新加的
// events 命令漏在清单外，页面上新的「最近事件」块于是只显示这四个英文单词——在真机上才
// 看到，当时的检查都没有看这一块（2026-12-16）。

func pageCommands(t *testing.T) (used map[string][]string, granted map[string]bool) {
	t.Helper()
	used = map[string][]string{}
	call := regexp.MustCompile(`\brpc\('([a-z][a-z-]*)'`)
	err := filepath.Walk(filepath.Join("luci-app-tailcoop", "htdocs"), func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".js") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			used[m[1]] = append(used[m[1]], filepath.Base(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("luci-app-tailcoop", "root", "usr", "share", "rpcd", "acl.d", "luci-app-tailcoop.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the ACL is not JSON: %v", err)
	}
	app, ok := doc["luci-app-tailcoop"]
	if !ok {
		t.Fatalf("the ACL has no section luci-app-tailcoop: %s", raw)
	}
	granted = map[string]bool{}
	entry := regexp.MustCompile(`^/usr/bin/tailcoop rpc ([a-z][a-z-]*) \*$`)
	for _, m := range regexp.MustCompile(`"(/usr/bin/tailcoop [^"]*)"`).FindAllStringSubmatch(string(app), -1) {
		if e := entry.FindStringSubmatch(m[1]); len(e) == 2 {
			granted[e[1]] = true
		}
	}
	return used, granted
}

func TestEveryPageCommandHasItsExecGrant(t *testing.T) {
	used, granted := pageCommands(t)
	if len(used) < 10 || len(granted) < 10 {
		t.Fatalf("read %d commands from the pages and %d from the ACL: too few, the reading is off", len(used), len(granted))
	}
	for cmd, files := range used {
		if !granted[cmd] {
			t.Errorf("the page calls rpc %q (%s), the ACL does not grant it: rpcd answers Permission denied", cmd, strings.Join(files, ", "))
		}
	}
	// The commands the pages reach the daemon's texts through.
	for _, cmd := range []string{"status", "events", "logs", "doctor", "usage", "pay", "regions"} {
		if !granted[cmd] {
			t.Errorf("the ACL must grant the read-only rpc %q", cmd)
		}
	}
	if granted["version"] != true {
		t.Error("the ACL used to grant rpc version; it is gone")
	}
}
