// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: Apache-2.0

package main

// The catalogue compiler is only right if LuCI finds every translation, so these tests pin it
// to LuCI's own code: the hash table below was computed with sfh_hash() of lmo.c (the reader
// on the router) and sfh() of cbi.js (the browser) — for 23.05, 24.10 and 25.12, which agree —
// on the app's msgids and on length, non-ASCII and whitespace edge cases.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// msgid (as written in the sources) -> index key of its canonical form.
var sfhVectors = map[string]string{
	" lead":                "dc2947bc",
	"%d h ago":             "cfeb880b",
	"%d min ago":           "1fcbdd59",
	"%d s ago":             "464da31d",
	"(no log entries yet)": "8d917ec1",
	"(start the service the first time after installing)": "c413697a",
	". ":                  "009e2b73",
	"6-digit code":        "3bfed876",
	"Account":             "1cb97469",
	"Account device code": "edd5a573",
	"Activate":            "066728a5",
	"Activated":           "5d28c8eb",
	"Activation code":     "f6e96c99",
	"Activation code (sent after the Telegram purchase)": "b89539f8",
	"Alipay":                   "d530a473",
	"Auto-connect":             "438de767",
	"Auto-connect: ":           "d1535e29",
	"Buy on Telegram":          "2ed27094",
	"Cannot read the status: ": "bff4897f",
	"Check again":              "defcf6af",
	"Checking…":                "155a07ec",
	"Client program not found: install tailcoop and luci-app-tailcoop, then start the service (/etc/init.d/tailcoop start).": "e8ba21a5",
	"Code":                                  "6f31aebd",
	"Code sent to %s, valid for %d minutes": "65c7eafd",
	"Connect":                               "390e99f9",
	"Connect failed":                        "4b576550",
	"Connected":                             "1d4e44c0",
	"Connecting…":                           "349906f7",
	"Connection":                            "3c74b91a",
	"Copy":                                  "652dfae4",
	"Current plan":                          "a3395274",
	"Daemon unreachable: ":                  "a4994f41",
	"Data / period":                         "70a80326",
	"Device":                                "be021833",
	"Device code sign-in":                   "d7b28a8b",
	"Diagnostics":                           "a0c974c7",
	"Disconnect":                            "6952986f",
	"Disconnect failed":                     "2c94f0c4",
	"Disconnected":                          "f1d942c0",
	"Email":                                 "d6168759",
	"Email address":                         "320f2a6b",
	"Email code":                            "0cd16109",
	"Endpoint ":                             "2888f69d",
	"Enter this code: ":                     "9d3adbe6",
	"Enter your email address to receive a 6-digit code (valid for 10 minutes). New addresses are registered on first sign-in.": "af0b6fb3",
	"Error: ": "be3fc9f5",
	"Exit":    "c331ca97",
	"Failed":  "618fd7e2",
	"Fallback: paste an account token (g_…) and an order number to activate.": "5becbc28",
	"Fetching purchase options…":       "2ff819f6",
	"Free tier":                        "661e22d6",
	"Handshake %s":                     "f7a35edd",
	"I have read and agree to":         "754b26f7",
	"Invalid response from the daemon": "00739061",
	"Last error: ":                     "89c1edcd",
	"Loading…":                         "f9dcae6e",
	"Log out":                          "f5cd233a",
	"Log out failed":                   "e4e8ac8b",
	"Log out? The device credentials are erased and the tunnel is disconnected.":                                                                                          "04d8a2fa",
	"LuCI exec permission is not in effect (Permission denied): after installing or upgrading the app, reload rpcd (/etc/init.d/rpcd restart) and sign in to LuCI again.": "ec040480",
	"No handshake yet":               "a5d43fc4",
	"No plans available to purchase": "6ccb6a58",
	"Not logged in":                  "b61520db",
	"OK":                             "db65b8f5",
	"Obfuscation: ":                  "dbfda178",
	"Off":                            "46bf098c",
	"On":                             "9dcf5544",
	"Online purchase is not open yet, please use an activation code.":                                   "e1d2b0e1",
	"Open the link in a browser on any device, sign in with your account, then come back to this page.": "b9df01dd",
	"Open the sign-in page in a browser (or copy the link to your phone)":                               "9e8e4ebb",
	"Order": "7ab0d7b4",
	"Order number (leave empty for the free tier)":       "819c8386",
	"Payment methods: ":                                  "ee78e851",
	"Period":                                             "bbff55ea",
	"Period ends":                                        "e8f9414c",
	"Plan":                                               "02763230",
	"Plan catalogue":                                     "1b230964",
	"Plans and activation codes":                         "64bf6cee",
	"Please enter an email address":                      "27e3e612",
	"Please enter the activation code":                   "030db86d",
	"Please enter the code from the email":               "aba4ec05",
	"Please enter the token":                             "e388ce92",
	"Please request the code first":                      "f7a0c654",
	"Please tick the box to accept the terms of service": "08984c37",
	"Please wait…":                                       "e86b5413",
	"Price":                                              "9d6c6cbb",
	"Purchase":                                           "70e7fb48",
	"Purchase steps":                                     "5c4b4142",
	"Reading…":                                           "69e444d6",
	"Recent log":                                         "e2e5da78",
	"Reconnecting to %s…":                                "e283e750",
	"Redeem":                                             "e5306db8",
	"Redeemed: %s (%d days)":                             "78cc0a56",
	"Refresh":                                            "6eb360d8",
	"Resend in %d s":                                     "a2eab9d9",
	"Retry":                                              "ef5cc88e",
	"Self-test":                                          "0917d85c",
	"Send code":                                          "00f2c592",
	"Sign in and activate":                               "e3632bd2",
	"Sign in to TailCoop":                                "d9a6fe67",
	"Signed in":                                          "75c086dd",
	"Since ":                                             "315e83f0",
	"Start sign-in":                                      "0c4c27b9",
	"Status":                                             "663359c9",
	"Step 1":                                             "8692a654",
	"Step 2":                                             "032f1e69",
	"Switch exit":                                        "5231d638",
	"Switch failed":                                      "e48ca1dc",
	"The tunnel daemon is not running: ":                 "16e9c8f6",
	"This period":                                        "b61ab0a4",
	"Timed out, please start again":                      "8454b0b7",
	"Token":                                              "4d90e934",
	"Total":                                              "ba19c0bb",
	"Traffic":                                            "93a3f9dd",
	"Unknown error":                                      "498bcdad",
	"Usage":                                              "3379876a",
	"Valid until ":                                       "72aa898c",
	"Waiting for the first handshake…":                   "198c8740",
	"Waiting for the sign-in to complete…":               "fc010bcd",
	"WeChat Pay":                                         "a8aff221",
	"a":                                                  "115ea782",
	"ab":                                                 "516b8b44",
	"abc":                                                "d2be198a",
	"abcd":                                               "dad8b8db",
	"abcde":                                              "51ed072e",
	"g_… account token":                                  "1a78cff8",
	"small data allowance, upgrade by purchasing or redeeming an activation code": "24f83141",
	"trail ":                    "093585d6",
	"x  y":                      "d93b9bbb",
	"中文":                        "fc443d19",
	"简体中文 (Simplified Chinese)": "f8a6a3f8",
}

func TestSuperFastHashMatchesLuCI(t *testing.T) {
	for s, want := range sfhVectors {
		if got := fmt.Sprintf("%08x", lmoKey(s)); got != want {
			t.Errorf("lmoKey(%q) = %s, LuCI computes %s", s, got, want)
		}
		// A msgid that is its own canonical form is hashed as is.
		if lmoCanonical(s) == s {
			if got := fmt.Sprintf("%08x", superFastHash([]byte(s))); got != want {
				t.Errorf("superFastHash(%q) = %s, LuCI computes %s", s, got, want)
			}
		}
	}
	if len(sfhVectors) < 130 {
		t.Fatalf("reference table has only %d entries", len(sfhVectors))
	}
}

func TestLmoCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"Error: ":         "Error:",
		"  a \t b\n\n c ": "a b c",
		"x  y":            "x y",
		"中文":              "中文",
		"":                "",
		"   ":             "",
	} {
		if got := lmoCanonical(in); got != want {
			t.Errorf("lmoCanonical(%q) = %q, want %q", in, got, want)
		}
	}
}

// readLMO is the reader's view of a catalogue (lmo.c: index offset in the last 4 bytes).
func readLMO(t *testing.T, b []byte) (map[uint32]string, [][]byte) {
	t.Helper()
	if len(b) < 8 || len(b)%4 != 0 {
		t.Fatalf("not an lmo file: %d bytes", len(b))
	}
	idx := int(b[len(b)-4])<<24 | int(b[len(b)-3])<<16 | int(b[len(b)-2])<<8 | int(b[len(b)-1])
	if idx >= len(b) || (len(b)-idx-4)%16 != 0 {
		t.Fatalf("bad index offset %d for %d bytes", idx, len(b))
	}
	out := map[uint32]string{}
	var keys []uint32
	for off := idx; off < len(b)-4; off += 16 {
		be := func(i int) uint32 {
			o := off + 4*i
			return uint32(b[o])<<24 | uint32(b[o+1])<<16 | uint32(b[o+2])<<8 | uint32(b[o+3])
		}
		key, valID, valOff, valLen := be(0), be(1), be(2), be(3)
		if _, dup := out[key]; dup {
			t.Fatalf("duplicate key %08x", key)
		}
		// val_id is the plural form + 1: 1 for an ordinary entry
		if valID < 1 || valID > 100 {
			t.Fatalf("row %08x: val_id = %d, out of range", key, valID)
		}
		if int(valOff)+int(valLen) > idx {
			t.Fatalf("row %08x: value outside the data area", key)
		}
		out[key] = string(b[valOff : valOff+valLen])
		// the padding after a value is NUL
		for p := valOff + valLen; p < valOff+valLen+uint32((4-valLen%4)%4); p++ {
			if b[p] != 0 {
				t.Fatalf("row %08x: byte after the value is not NUL", key)
			}
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	if want := fmt.Sprintf("%x", keys); want == "" {
		t.Fatal("empty catalogue")
	}
	return out, [][]byte{b[:idx], b[idx : len(b)-4]}
}

func TestCompileLMOLayout(t *testing.T) {
	entries, err := parsePO([]byte(`msgid ""
msgstr ""
"Content-Type: text/plain; charset=UTF-8"

#, fuzzy
msgid "Fuzzy"
msgstr "模糊"

msgid "Hello"
msgstr "你好"

msgid "Same"
msgstr "Same"

msgid "Empty"
msgstr ""

msgid "With\nnewline"
msgstr "a\nb"

#~ msgid "Old"
#~ msgstr "旧"

msgid "ctx"
msgstr "ignored"

msgid ""
msgstr ""

msgid "Plural %d"
msgid_plural "Plurals %d"
msgstr[0] "单数 %d"
msgstr[1] "复数 %d"
`))
	if err != nil {
		t.Fatal(err)
	}
	lmo, n := compileLMO(entries)
	if n != 5 {
		t.Fatalf("%d entries, want 5 (fuzzy, identical, empty and obsolete ones are dropped)", n)
	}
	tr, parts := readLMO(t, lmo)
	for key, want := range map[string]string{
		"Hello":          "你好",
		"With\nnewline":  "a\nb",
		"Plural %d\x020": "单数 %d",
		"Plural %d\x021": "复数 %d",
	} {
		if got := tr[lmoKey(key)]; got != want {
			t.Errorf("translation of %q = %q, want %q", key, got, want)
		}
	}
	// Layout, byte for byte, for the data area: "你好" (6 bytes) + 2 NUL, then "a\nb" + 1 NUL …
	data, index := parts[0], parts[1]
	if want := append([]byte("你好"), 0, 0); !bytes.Equal(data[:8], want) {
		t.Errorf("first value not at offset 0 with NUL padding: %x", data[:8])
	}
	if len(index)%16 != 0 {
		t.Errorf("index rows are not 16 bytes each: %d", len(index))
	}
	for i := 16; i < len(index); i += 16 {
		if bytes.Compare(index[i-16:i-12], index[i:i+4]) >= 0 {
			t.Errorf("index not sorted by key at row %d", i/16)
		}
	}
	if got, want := len(lmo), len(data)+len(index)+4; got != want {
		t.Errorf("file size %d, want %d", got, want)
	}
	if empty, n := compileLMO([]poEntry{{id: "x", strs: []string{""}}}); empty != nil || n != 0 {
		t.Error("a catalogue with nothing translated must be empty")
	}
}

func TestParsePO(t *testing.T) {
	entries, err := parsePO([]byte(`# comment
#. another
msgid ""
msgstr "Content-Type: text/plain; charset=UTF-8\n"

msgid "a \"quoted\" \\ backslash\ttab"
msgstr "x"

msgid ""
"multi "
"line"
msgstr "m"

msgid "ctxt-only"
msgstr ""

msgctxt "menu"
msgid "Open"
msgstr "打开"
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []poEntry{
		{id: "a \"quoted\" \\ backslash\ttab", strs: []string{"x"}},
		{id: "multi line", strs: []string{"m"}},
		{id: "ctxt-only", strs: []string{""}},
		{ctxt: "menu", id: "Open", strs: []string{"打开"}},
	}
	if len(entries) != len(want) {
		t.Fatalf("%d entries, want %d: %+v", len(entries), len(want), entries)
	}
	for i := range want {
		if !reflect.DeepEqual(entries[i], want[i]) {
			t.Errorf("entry %d = %+v, want %+v", i, entries[i], want[i])
		}
	}
	for _, bad := range []string{"msgid x\n", "msgstr \"a\"\n", "\"orphan\"\n", "msgid \"a\"\n\"b\n"} {
		if _, err := parsePO([]byte(bad)); err == nil {
			t.Errorf("parsePO(%q) accepted a broken file", bad)
		}
	}
}

var msgidCall = regexp.MustCompile(`_\('([^'\\]*)'\)`)

// TestCatalogueCoversSources: every string the pages pass to _() has a non-empty zh-cn
// translation with the same format placeholders, and the catalogue has nothing stale.
func TestCatalogueCoversSources(t *testing.T) {
	app := filepath.Join("..", "luci-app-tailcoop")
	res := filepath.Join(app, "htdocs", "luci-static", "resources")
	msgids := map[string]bool{}
	for _, f := range []string{"tailcoop.js", "view/tailcoop/overview.js", "view/status/include/80_tailcoop.js"} {
		src, err := os.ReadFile(filepath.Join(res, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgidCall.FindAllStringSubmatch(string(src), -1) {
			msgids[m[1]] = true
		}
	}
	read := func(po string) map[string]string {
		src, err := os.ReadFile(filepath.Join(app, "po", po))
		if err != nil {
			t.Fatal(err)
		}
		entries, err := parsePO(src)
		if err != nil {
			t.Fatalf("%s: %v", po, err)
		}
		out := map[string]string{}
		for _, e := range entries {
			if _, dup := out[e.id]; dup {
				t.Errorf("%s: msgid %q appears twice", po, e.id)
			}
			if len(e.strs) > 0 {
				out[e.id] = e.strs[0]
			}
		}
		return out
	}
	zh := read(filepath.Join("zh-cn", "tailcoop.po"))
	for id := range msgids {
		if zh[id] == "" {
			t.Errorf("_('%s') has no zh-cn translation", id)
		}
	}
	for id, str := range zh {
		if !msgids[id] {
			t.Errorf("zh-cn translates %q, which no source passes to _()", id)
		}
		if placeholders(id) != placeholders(str) {
			t.Errorf("%q -> %q: format placeholders differ", id, str)
		}
	}
	tmpl := read(filepath.Join("templates", "tailcoop.pot"))
	for id := range msgids {
		if _, ok := tmpl[id]; !ok {
			t.Errorf("po/templates/tailcoop.pot lacks %q", id)
		}
	}
	for id := range tmpl {
		if !msgids[id] {
			t.Errorf("po/templates/tailcoop.pot has stale %q", id)
		}
	}
}

func placeholders(s string) string {
	var out []string
	for i := 0; i < len(s)-1; i++ {
		if s[i] == '%' && strings.ContainsAny(s[i+1:], "sdqj%") {
			out = append(out, s[i:i+2])
			i++
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestBuildI18nIPK(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "luci-i18n-tailcoop-zh-cn_0.1.0-1_all.ipk")
	root := filepath.Join(dir, "i18n-root")
	po := filepath.Join("..", "luci-app-tailcoop", "po", "zh-cn", "tailcoop.po")
	if err := buildI18nIPK("0.1.0", "1", "zh-cn", "简体中文 (Simplified Chinese)", po, out, root); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][6]string{
		{"0.1.0", "1", "", "x", po, out}, {"0.1.0", "1", "zh_cn", "x", po, out}, {"0.1.0", "1", "zh-cn", "", po, out},
	} {
		if err := buildI18nIPK(args[0], args[1], args[2], args[3], args[4], filepath.Join(dir, "bad.ipk"), ""); err == nil {
			t.Errorf("lang %q label %q accepted", args[2], args[3])
		}
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	files := ipkMembers(t, raw)
	control, _ := tarMember(t, files["./control.tar.gz"], "./control")
	for _, want := range []string{
		"Package: luci-i18n-tailcoop-zh-cn\n", "Version: 0.1.0-1\n", "Depends: libc, luci-app-tailcoop\n",
		"Section: luci\n", "Architecture: all\n", "Description: Translation for luci-app-tailcoop - 简体中文 (Simplified Chinese)\n",
	} {
		if !strings.Contains(string(control), want) {
			t.Errorf("control lacks %q:\n%s", want, control)
		}
	}
	postinst, _ := tarMember(t, files["./control.tar.gz"], "./postinst")
	if !strings.Contains(string(postinst), "default_postinst $0 $@") {
		t.Errorf("postinst does not run default_postinst:\n%s", postinst)
	}
	lmo, ok := tarMember(t, files["./data.tar.gz"], "./usr/lib/lua/luci/i18n/tailcoop.zh-cn.lmo")
	if !ok {
		t.Fatal("the package does not carry the catalogue")
	}
	tr, _ := readLMO(t, lmo)
	if tr[lmoKey("Connection")] != "连接" || tr[lmoKey("Usage")] != "流量" {
		t.Error("the packaged catalogue does not translate the app's strings")
	}
	uci, ok := tarMember(t, files["./data.tar.gz"], "./etc/uci-defaults/luci-i18n-tailcoop-zh-cn")
	if !ok || strings.TrimSpace(string(uci)) != "uci set luci.languages.zh_cn='简体中文 (Simplified Chinese)'; uci commit luci" {
		t.Errorf("uci-defaults script = %q", uci)
	}
	// -root-out is the tree apk-mkpkg.sh packs: the same files as the ipk, plus the .label
	// that gives the language pack its description.
	var names []string
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			names = append(names, strings.TrimPrefix(p, root+"/"))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	if want := ".label, etc/uci-defaults/luci-i18n-tailcoop-zh-cn, usr/lib/lua/luci/i18n/tailcoop.zh-cn.lmo"; strings.Join(names, ", ") != want {
		t.Fatalf("-root-out wrote %v, want %s", names, want)
	}
	if b, err := os.ReadFile(filepath.Join(root, ".label")); err != nil || string(b) != "简体中文 (Simplified Chinese)\n" {
		t.Errorf(".label = %q, %v", b, err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "usr/lib/lua/luci/i18n/tailcoop.zh-cn.lmo")); !bytes.Equal(got, lmo) {
		t.Error("-root-out catalogue differs from the packaged one")
	}
	if b, err := os.ReadFile(filepath.Join(root, "etc/uci-defaults/luci-i18n-tailcoop-zh-cn")); err != nil || !bytes.Equal(b, uci) {
		t.Error("-root-out uci-defaults script differs from the packaged one")
	}
}

func tarMember(t *testing.T, tgz []byte, name string) ([]byte, bool) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err != nil {
			return nil, false
		}
		if h.Name == name {
			var b bytes.Buffer
			if _, err := b.ReadFrom(tr); err != nil {
				t.Fatal(err)
			}
			return b.Bytes(), true
		}
	}
}
