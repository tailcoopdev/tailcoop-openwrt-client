// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package wgconfig

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// i18n_test.go — 路由器页面双语（zh / en）后，服务端随错误给的英文说明（messageEn）与
// 出口的英文名（labelEn）（2026-12-16）。两者都是只增的字段：老服务端没有，行为与原来相同。

func TestErrServerEnglish(t *testing.T) {
	cases := []struct {
		e    *ErrServer
		want string
	}{
		{&ErrServer{Code: "DEVICE_LIMIT", Message: "设备数已达上限", MessageEN: "Device limit reached"}, "DEVICE_LIMIT: Device limit reached"},
		{&ErrServer{Message: "中文", MessageEN: "English"}, "English"},
		{&ErrServer{Code: "X", Message: "服务端没给英文"}, "X: 服务端没给英文"},
	}
	for _, c := range cases {
		if got := c.e.English(); got != c.want {
			t.Errorf("%+v.English() = %q, want %q", c.e, got, c.want)
		}
	}
	if got := (&ErrServer{Code: "DEVICE_LIMIT", Message: "设备数已达上限", MessageEN: "Device limit reached"}).Error(); got != "DEVICE_LIMIT: 设备数已达上限" {
		t.Errorf("Error() changed: %q", got)
	}
}

func TestFetchReadsTheEnglishMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"DEVICE_LIMIT","message":"设备数已达上限，请先移除其他设备","messageEn":"Device limit reached, please remove another device first"}}`))
	}))
	defer srv.Close()
	_, _, err := Fetch(srv.URL, "g_tok", "cHVi", "dev-1", "", "openwrt")
	var es *ErrServer
	if !errors.As(err, &es) {
		t.Fatalf("want an ErrServer, got %v", err)
	}
	if es.Message != "设备数已达上限，请先移除其他设备" || es.English() != "DEVICE_LIMIT: Device limit reached, please remove another device first" {
		t.Fatalf("message = %q, English = %q", es.Message, es.English())
	}
}

func TestFetchRegionsLabelEn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"regions":[{"region":"usw","label":"美国西部","labelEn":"US West","default":"true"},{"region":"zzz","label":"自定义","default":"false"}],"default":"usw"}`))
	}))
	defer srv.Close()
	rs, err := FetchRegions(srv.URL, "g_tok")
	if err != nil || len(rs) != 2 {
		t.Fatalf("FetchRegions: %v (%+v)", err, rs)
	}
	if rs[0].Code != "usw" || rs[0].Label != "美国西部" || rs[0].LabelEN != "US West" || !rs[0].Default {
		t.Errorf("first region: %+v", rs[0])
	}
	if rs[1].LabelEN != "" || rs[1].Label != "自定义" || rs[1].Default {
		t.Errorf("a region without an English name: %+v", rs[1])
	}
	exits := ExitCandidates(srv.URL, "g_tok", nil)
	if len(exits) != 2 || exits[0].LabelEN != "US West" || exits[0].Label != "美国西部" || exits[1].LabelEN != "" {
		t.Errorf("ExitCandidates: %+v", exits)
	}
}
