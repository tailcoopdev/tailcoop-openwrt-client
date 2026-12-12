// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package common

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// mock 支付后端：/pay/plans 目录、/pay/create 创建（MOCK_AUTOPAY=1 时立即
// paid）、/pay/status 查询（paid 时透出 orderId）。
func newPayMock(t *testing.T, autopay bool) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /pay/plans", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"plans": []Plan{
			{PlanID: "p_m", PriceCents: 3000, Currency: "CNY", DurationDays: 30},
			{PlanID: "p_q", PriceCents: 8000, Currency: "CNY", DurationDays: 90},
			{PlanID: "p_y", PriceCents: 30000, Currency: "CNY", DurationDays: 365},
		}})
	})
	statuses := map[string]string{}
	mux.HandleFunc("POST /pay/create", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ PlanID, Channel string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		pid := "pay-" + req.PlanID + "-" + req.Channel
		st := "pending"
		if autopay {
			st = "paid"
		}
		statuses[pid] = st
		_ = json.NewEncoder(w).Encode(map[string]any{
			"paymentId": pid, "orderId": "ord-fixed-001", "planId": req.PlanID,
			"amountCents": 3000, "qrContent": "weixin://wxpay/xyz", "status": st,
		})
	})
	mux.HandleFunc("GET /pay/status", func(w http.ResponseWriter, r *http.Request) {
		pid := r.URL.Query().Get("paymentId")
		st, ok := statuses[pid]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		out := map[string]any{"paymentId": pid, "status": st, "channel": "wechat"}
		if st == "paid" {
			out["orderId"] = "ord-fixed-001"
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestFetchPlans(t *testing.T) {
	base := newPayMock(t, true)
	plans, err := FetchPlans(base, "tok-1")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(plans) != 3 || plans[0].PlanID != "p_m" || plans[0].DurationDays != 30 {
		t.Fatalf("plans = %+v", plans)
	}
	if _, err := FetchPlans(base, "wrong"); err == nil {
		t.Fatal("want auth error")
	}
}
