// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: Apache-2.0

package main

// LuCI translations for the app: compile a gettext .po file into the .lmo catalogue LuCI loads
// (luci-i18n-tailcoop-<lang> installs /usr/lib/lua/luci/i18n/tailcoop.<lang>.lmo).
//
//	mkpkg lmo  -po po/zh-cn/tailcoop.po -out tailcoop.zh-cn.lmo
//	mkpkg i18n -version 0.1.0 -lang zh-cn -label '简体中文 (Simplified Chinese)' -po po/zh-cn/tailcoop.po -out dist/luci-i18n-tailcoop-zh-cn_0.1.0-1_all.ipk -root-out dist/i18n-root
//
// The file is what LuCI's reader expects (modules/luci-base/src/lib/lmo.[ch] of the LuCI
// feed, Apache-2.0, Copyright Jo-Philipp Wich; written by the official po2lmo):
//
//	value strings, each padded with NUL bytes to a multiple of 4
//	index rows sorted by key: uint32be key_id, val_id, offset, length
//	uint32be byte offset of the index
//
// key_id is Paul Hsieh's SuperFastHash over the canonical msgid — whitespace runs collapsed
// to one space, ends trimmed — in UTF-8, seeded with the byte length. It is the number the
// browser computes in cbi.js's _() to look the translation up in window.TR, which the
// dispatcher builds from the installed catalogues.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// lmoBase is the catalogue name: the view class is view.tailcoop.overview.
const lmoBase = "tailcoop"

type lmoRow struct {
	keyID, valID, offset, length uint32
}

// superFastHash is sfh_hash() of lmo.c with init = len(data). The bytes >= 0x80 are read as
// signed chars in the two tail cases, exactly as the C does.
func superFastHash(data []byte) uint32 {
	n := len(data)
	if n == 0 {
		return 0
	}
	hash := uint32(n)
	rem := n & 3
	for n >>= 2; n > 0; n-- {
		hash += uint32(binary.LittleEndian.Uint16(data))
		tmp := (uint32(binary.LittleEndian.Uint16(data[2:])) << 11) ^ hash
		hash = (hash << 16) ^ tmp
		data = data[4:]
		hash += hash >> 11
	}
	switch rem {
	case 3:
		hash += uint32(binary.LittleEndian.Uint16(data))
		hash ^= hash << 16
		hash ^= uint32(int32(int8(data[2]))) << 18
		hash += hash >> 11
	case 2:
		hash += uint32(binary.LittleEndian.Uint16(data))
		hash ^= hash << 11
		hash += hash >> 17
	case 1:
		hash += uint32(int32(int8(data[0])))
		hash ^= hash << 10
		hash += hash >> 1
	}
	hash ^= hash << 3
	hash += hash >> 5
	hash ^= hash << 4
	hash += hash >> 17
	hash ^= hash << 25
	hash += hash >> 6
	return hash
}

// lmoCanonical is the whitespace rule of lmo_canon_hash(): isspace() of the C locale.
func lmoCanonical(s string) string {
	out := make([]byte, 0, len(s))
	prevSpace := true
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\v', '\f', '\r':
			if !prevSpace {
				out = append(out, ' ')
			}
			prevSpace = true
		default:
			out = append(out, s[i])
			prevSpace = false
		}
	}
	if len(out) > 0 && out[len(out)-1] == ' ' {
		out = out[:len(out)-1]
	}
	return string(out)
}

// lmoKey is the index key of a msgid, with its context and plural form already joined in.
func lmoKey(key string) uint32 {
	return superFastHash([]byte(lmoCanonical(key)))
}

type poEntry struct {
	ctxt, id, plural string
	strs             []string // msgstr, or msgstr[0..n] of a plural entry
	fuzzy            bool
}

// key is what LuCI hashes for the n-th form: ctxt \1 msgid [\2 n].
func (e poEntry) key(n int) string {
	k := e.id
	if e.ctxt != "" {
		k = e.ctxt + "\x01" + e.id
	}
	if e.plural != "" {
		k += "\x02" + strconv.Itoa(n)
	}
	return k
}

// parsePO reads the gettext entries of a .po file: an entry starts at msgctxt or msgid, "…"
// lines continue the string before them. The header (empty msgid), obsolete (#~) and fuzzy
// entries are left out.
func parsePO(src []byte) ([]poEntry, error) {
	var entries []poEntry
	var cur *poEntry
	var field *string
	pendingFuzzy := false

	flush := func() {
		if cur != nil && cur.id != "" && !cur.fuzzy {
			entries = append(entries, *cur)
		}
		cur, field = nil, nil
	}
	start := func() {
		if cur == nil {
			cur = &poEntry{fuzzy: pendingFuzzy}
			pendingFuzzy = false
		}
	}
	set := func(dst *string, rest string) error {
		s, err := poQuoted(rest)
		if err != nil {
			return err
		}
		*dst = s
		field = dst
		return nil
	}

	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "#,") && strings.Contains(line, "fuzzy") {
				pendingFuzzy = true
			}
			continue
		}
		var err error
		switch {
		case strings.HasPrefix(line, "msgctxt "):
			if cur != nil && (cur.id != "" || len(cur.strs) > 0) {
				flush()
			}
			start()
			err = set(&cur.ctxt, line[len("msgctxt "):])
		case strings.HasPrefix(line, "msgid_plural "):
			if cur == nil {
				return nil, errors.New("msgid_plural without msgid")
			}
			err = set(&cur.plural, line[len("msgid_plural "):])
		case strings.HasPrefix(line, "msgid "):
			if cur != nil && (cur.id != "" || len(cur.strs) > 0) {
				flush()
			}
			start()
			err = set(&cur.id, line[len("msgid "):])
		case strings.HasPrefix(line, "msgstr["):
			end := strings.IndexByte(line, ']')
			if cur == nil || end < 0 {
				return nil, fmt.Errorf("cannot parse %q", line)
			}
			n, nerr := strconv.Atoi(line[len("msgstr["):end])
			if nerr != nil || n > 99 {
				return nil, fmt.Errorf("cannot parse %q", line)
			}
			for len(cur.strs) <= n {
				cur.strs = append(cur.strs, "")
			}
			err = set(&cur.strs[n], line[end+1:])
		case strings.HasPrefix(line, "msgstr "):
			if cur == nil {
				return nil, errors.New("msgstr without msgid")
			}
			cur.strs = append(cur.strs[:0], "")
			err = set(&cur.strs[0], line[len("msgstr "):])
		case strings.HasPrefix(line, "\""):
			if field == nil {
				return nil, fmt.Errorf("continuation without a string: %q", line)
			}
			var s string
			if s, err = poQuoted(line); err == nil {
				*field += s
			}
		default:
			return nil, fmt.Errorf("cannot parse %q", line)
		}
		if err != nil {
			return nil, err
		}
	}
	flush()
	return entries, nil
}

// poQuoted unescapes the "…" of a po line.
func poQuoted(rest string) (string, error) {
	rest = strings.TrimSpace(rest)
	if len(rest) < 2 || rest[0] != '"' || rest[len(rest)-1] != '"' {
		return "", fmt.Errorf("not a quoted string: %s", rest)
	}
	var b strings.Builder
	body := rest[1 : len(rest)-1]
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(body) {
			return "", errors.New("trailing backslash in " + rest)
		}
		switch body[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '"', '\\':
			b.WriteByte(body[i])
		default:
			return "", fmt.Errorf("unknown escape \\%c in %s", body[i], rest)
		}
	}
	return b.String(), nil
}

// compileLMO writes the catalogue and reports how many entries it holds (nil, 0 when
// nothing in entries is translated).
func compileLMO(entries []poEntry) ([]byte, int) {
	var data bytes.Buffer
	var rows []lmoRow
	seen := map[uint32]bool{}
	add := func(key, val string, form int) {
		k := lmoKey(key)
		// An untranslated (empty) or identical entry would only map a text onto itself.
		if k == 0 || val == "" || k == superFastHash([]byte(val)) || seen[k] {
			return
		}
		seen[k] = true
		off := uint32(data.Len())
		data.WriteString(val)
		for data.Len()%4 != 0 {
			data.WriteByte(0)
		}
		rows = append(rows, lmoRow{k, uint32(form + 1), off, uint32(len(val))})
	}
	for _, e := range entries {
		if e.plural != "" {
			for i, s := range e.strs {
				add(e.key(i), s, i)
			}
		} else if len(e.strs) > 0 {
			add(e.key(0), e.strs[0], 0)
		}
	}
	if len(rows) == 0 {
		return nil, 0
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].keyID < rows[j].keyID })
	var out bytes.Buffer
	out.Write(data.Bytes())
	for _, r := range rows {
		for _, v := range []uint32{r.keyID, r.valID, r.offset, r.length} {
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], v)
			out.Write(b[:])
		}
	}
	var trailer [4]byte
	binary.BigEndian.PutUint32(trailer[:], uint32(data.Len()))
	out.Write(trailer[:])
	return out.Bytes(), len(rows)
}

func buildLMO(poPath, out string) error {
	lmo, n, err := lmoFromPO(poPath)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s has no translated entries", poPath)
	}
	return os.WriteFile(out, lmo, 0o644)
}

// lmoFromPO compiles the catalogue and also reports its number of entries.
func lmoFromPO(poPath string) ([]byte, int, error) {
	src, err := os.ReadFile(poPath)
	if err != nil {
		return nil, 0, err
	}
	entries, err := parsePO(src)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", poPath, err)
	}
	lmo, n := compileLMO(entries)
	return lmo, n, nil
}

var langCode = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// i18nPostinst is the postinst luci.mk gives every translation package: default_postinst runs
// the package's own /etc/uci-defaults scripts (which register the language in luci.languages,
// so the "auto" detection and the language selector know it) and drops the LuCI caches.
const i18nPostinst = "#!/bin/sh\n[ \"${IPKG_NO_SCRIPT}\" = \"1\" ] && exit 0\n[ -s ${IPKG_INSTROOT}/lib/functions.sh ] || exit 0\n. ${IPKG_INSTROOT}/lib/functions.sh\ndefault_postinst $0 $@\n"

// buildI18nIPK is luci.mk's LuciTranslation package for the app: the compiled catalogue under
// /usr/lib/lua/luci/i18n/ and the uci-defaults script, arch all, depending on the app.
// rootOut, when given, receives the same file tree for apk-mkpkg.sh.
func buildI18nIPK(ver, release, lang, label, poPath, out, rootOut string) error {
	if !langCode.MatchString(lang) || label == "" {
		return fmt.Errorf("i18n needs -lang (e.g. zh-cn) and -label (e.g. '简体中文 (Simplified Chinese)')")
	}
	lmo, n, err := lmoFromPO(poPath)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s has no translated entries", poPath)
	}
	pkg := "luci-i18n-" + lmoBase + "-" + lang
	uciLang := strings.ReplaceAll(lang, "-", "_")
	data := []fileEntry{
		{name: "usr", mode: 0o755, dir: true},
		{name: "usr/lib", mode: 0o755, dir: true},
		{name: "usr/lib/lua", mode: 0o755, dir: true},
		{name: "usr/lib/lua/luci", mode: 0o755, dir: true},
		{name: "usr/lib/lua/luci/i18n", mode: 0o755, dir: true},
		{name: "usr/lib/lua/luci/i18n/" + lmoBase + "." + lang + ".lmo", data: lmo, mode: 0o644},
		{name: "etc", mode: 0o755, dir: true},
		{name: "etc/uci-defaults", mode: 0o755, dir: true},
		{name: "etc/uci-defaults/" + pkg, data: []byte("uci set luci.languages." + uciLang + "='" + label + "'; uci commit luci\n"), mode: 0o644},
	}
	control := fmt.Sprintf("Package: %s\nVersion: %s-%s\nDepends: libc, luci-app-%s\nSection: luci\nArchitecture: all\nMaintainer: %s\nDescription: Translation for luci-app-%s - %s\n",
		pkg, ver, release, lmoBase, maintainer, lmoBase, label)
	if rootOut != "" {
		for _, e := range data {
			if e.dir {
				continue
			}
			p := filepath.Join(rootOut, e.name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, e.data, 0o644); err != nil {
				return err
			}
		}
		// Not part of the package: the language name apk-mkpkg.sh puts in its description.
		if err := os.WriteFile(filepath.Join(rootOut, ".label"), []byte(label+"\n"), 0o644); err != nil {
			return err
		}
	}
	return writeIPK(out, data, control, fileEntry{name: "postinst", data: []byte(i18nPostinst), mode: 0o755})
}
