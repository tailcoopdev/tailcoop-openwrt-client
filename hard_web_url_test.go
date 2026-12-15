// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A URL the service sent is an href on two admin pages. Only http(s) with a host gets through;
// everything a browser would treat as script, or would silently strip before deciding, is "".
func TestSafeURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com/terms":                 "https://example.com/terms",
		"http://192.168.1.1:8080/pay/terms?a=1&b=2": "http://192.168.1.1:8080/pay/terms?a=1&b=2",
		"HTTPS://EXAMPLE.COM/X":                     "HTTPS://EXAMPLE.COM/X",
		"https://[fd00::1]/x":                       "https://[fd00::1]/x",
		"javascript:alert(1)":                       "",
		"JavaScript:alert(1)":                       "",
		" javascript:alert(1)":                      "",
		"java\tscript:alert(1)":                     "",
		"jav\u0000ascript:alert(1)":                 "",
		"data:text/html,<script>alert(1)</script>":  "",
		"vbscript:msgbox(1)":                        "",
		"file:///etc/passwd":                        "",
		"ftp://example.com/x":                       "",
		" https://ok.example":                       "", // a browser strips the space and goes; the service did not send that
		"https://ok.example ":                       "",
		"https://ok.example\n":                      "",
		"https://":                                  "",
		"https:///path":                             "",
		"http:example.com":                          "",
		"https://user:pw@example.com/":              "", // userinfo: the browser goes to example.com, the user reads "user:pw"
		"//ok.example/x":                            "", // protocol-relative: the Go side wants a scheme; the pages accept it
		"https://ok.example/\u202ehost":             "", // a bidi override has no place in a link
		"":                                          "",
		"not a url":                                 "",
	} {
		if got := safeURL(raw); got != want {
			t.Errorf("safeURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// The rpc never hands a link with another scheme to the pages, whatever the service said.
func TestRPCLinksGoThroughSafeURL(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	links := legalLinks("HTTPS://Example.com/")
	if links[0].URL != "HTTPS://Example.com/pay/terms" { // svcBase drops the trailing slash
		t.Fatalf("legal link = %q", links[0].URL)
	}
	for _, l := range legalLinks("javascript:alert(1)") {
		if l.URL != "" {
			t.Fatalf("a legal link built from a non-http service address = %q", l.URL)
		}
	}
	// The device-code link comes from the service's answer and is rendered as an href by both pages.
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"deviceCode":"dc","userCode":"UC","verificationUrl":"javascript:alert(1)","expiresIn":600,"interval":5}`))
	}))
	t.Cleanup(svc.Close)
	if _, err := deviceLoginStart(svc.URL); err == nil {
		t.Fatal("a device login whose verification link is not http(s) was accepted")
	}
	// The pay command's purchase link is the service's configuration.
	fa, srv := newFakeAccount(t)
	if err := saveState(&State{SvcBase: srv.URL, Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t"}); err != nil {
		t.Fatal(err)
	}
	_ = fa
	out, _ := rpcDispatch("pay", "").(map[string]any)
	if out["buyUrl"] != "https://t.me/TailCoopBillingBot?start=buy" {
		t.Fatalf("buyUrl = %v", out["buyUrl"])
	}
}

// The account label is the e-mail address. It is masked in the activation log line, and the
// lines `rpc logs` returns are masked whatever wrote them.
func TestMaskEmail(t *testing.T) {
	for in, want := range map[string]string{
		"u@example.com":            "u***@example.com",
		"junjun.zhang@example.com": "j***@example.com",
		"张三@example.com":           "张***@example.com",
		"@example.com":             "***@example.com",
		"u@":                       "u***@",
		"usr_123":                  "usr_123",
		"token":                    "token",
		"":                         "",
	} {
		if got := maskEmail(in); got != want {
			t.Errorf("maskEmail(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"tailcoop: activated order= plan=free keyVersion=1 label=u@example.com": "tailcoop: activated order= plan=free keyVersion=1 label=u***@example.com",
		`{"email":"someone@example.com","code":"123456"}`:                       `{"email":"s***@example.com","code":"123456"}`,
		"from a.b+c@d-e.co.uk and x@y.io.":                                      "from a***@d-e.co.uk and x***@y.io.",
		"no address here":                                                       "no address here",
	} {
		if got := redactEmails(in); got != want {
			t.Errorf("redactEmails(%q) = %q, want %q", in, got, want)
		}
	}
}

// The activation log line must not carry the address (logread is world readable).
func TestActivationLogMasksTheLabel(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	_, srv := newFakeAccount(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := activateAndSave(srv.URL, "g_test", "someone@example.com", "", true, ""); err != nil {
		t.Fatalf("activateAndSave: %v", err)
	}
	if strings.Contains(buf.String(), "someone@example.com") {
		t.Fatalf("the activation log line carries the address: %q", strings.TrimSpace(buf.String()))
	}
	if !strings.Contains(buf.String(), "label=s***@example.com") {
		t.Fatalf("the activation log line does not name the masked label: %q", strings.TrimSpace(buf.String()))
	}
}

// `rpc logs` masks what the log holds, including lines written before it did.
func TestRPCLogsMaskAddresses(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TAILCOOP_STATE_DIR", dir)
	lines := "tailcoop: activated order= label=old@example.com\ntailcoop: tunnel up: region=usw\ntailcoop: {\"email\":\"x@y.co\"}\n"
	if err := os.WriteFile(filepath.Join(dir, daemonLogName), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if plat.Name() == "openwrt" {
		t.Skip("reads logread on OpenWrt, not the file")
	}
	got := rpcLogs(10)
	want := []string{"tailcoop: activated order= label=o***@example.com", "tailcoop: tunnel up: region=usw", `tailcoop: {"email":"x***@y.co"}`}
	if len(got) != len(want) {
		t.Fatalf("rpcLogs = %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rpcLogs[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	out, _ := rpcDispatch("logs", `{"lines":50}`).(map[string]any)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "old@example.com") {
		t.Fatalf("rpc logs returns the address: %s", b)
	}
}
