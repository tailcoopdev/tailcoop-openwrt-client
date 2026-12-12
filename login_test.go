// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tailcoopdev/tailcoop-openwrt-client/common"
)

// fakeAccount is the slice of the account backend a router login touches: activation, the
// sales configuration, the plan catalogue and the activation-code redeem. Response shapes
// follow server/handlers.go, payment.go, redeem.go.
type fakeAccount struct {
	mu           sync.Mutex
	orders       []string // orderId of every /vpn/activate request, in order
	failActivate bool
	failPlans    bool
	redeemErr    bool
	failRegions  bool
	botUsername  string
}

func newFakeAccount(t *testing.T) (*fakeAccount, *httptest.Server) {
	t.Helper()
	fa := &fakeAccount{botUsername: "TailCoopBillingBot"}
	mux := http.NewServeMux()
	mux.HandleFunc("/vpn/activate", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			OrderID string `json:"orderId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		fa.mu.Lock()
		fa.orders = append(fa.orders, req.OrderID)
		fail := fa.failActivate
		fa.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"INTERNAL","message":"内部错误，请重试"}}`))
			return
		}
		// As the paid-mode server does: an empty order is the account's free order.
		order, plan, until := req.OrderID, "free", "2026-12-11T00:00:00Z"
		if order == "" {
			order = "ord-free-u1"
		} else if order != "ord-free-u1" {
			plan, until = "month_100g", "2027-01-09T00:00:00Z"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"orderId":      order,
			"activation":   map[string]any{"key": "k-test", "keyVersion": 1, "keyExpiresAt": "2026-12-10T01:00:00Z"},
			"clientConfig": map[string]any{"exitRegion": "us", "exits": []map[string]any{{"region": "us", "hostname": "us.ts.net", "label": "美国"}}},
			"entitlement":  map[string]any{"planId": plan, "status": "active", "validUntil": until},
		})
	})
	mux.HandleFunc("/pay/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"redeemEnabled": true, "billingMode": "paid",
			"telegram": map[string]any{"enabled": true, "groupUrl": "https://t.me/+tailcoopGroup",
				"botUsername": fa.botUsername, "paymentNote": "", "methods": []string{"alipay", "usdt"}, "orderTtlMins": 30},
		})
	})
	mux.HandleFunc("/pay/plans", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fa.failPlans {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		const gib = int64(1) << 30 // int64: the fixture must also compile on 32-bit targets (cross vet)
		_ = json.NewEncoder(w).Encode(map[string]any{"plans": []map[string]any{
			{"planId": "free", "name": "Free 150M", "nameCn": "免费 150M", "priceCents": 0, "currency": "USD", "durationDays": 1, "quotaBytes": 150 << 20},
			{"planId": "day_10g", "name": "Day Pass 10G", "nameCn": "单日 10G", "priceCents": 100, "currency": "USD", "durationDays": 1, "quotaBytes": 10 * gib},
			{"planId": "month_100g", "name": "Monthly 100G", "nameCn": "包月 100G", "priceCents": 500, "currency": "USD", "durationDays": 30, "quotaBytes": 100 * gib},
			{"planId": "year_1t", "name": "Yearly 1T", "nameCn": "包年 1T", "priceCents": 1000, "currency": "USD", "durationDays": 365, "quotaBytes": 1024 * gib},
		}})
	})
	mux.HandleFunc("/pay/redeem", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if fa.redeemErr {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"INVALID_CODE","message":"激活码无效或已被使用"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"orderId":"ord-redeem-1","planId":"month_100g","durationDays":30,"startAt":"2026-12-10T00:00:00Z"}`))
	})
	// As on production: the WireGuard region list is longer than the legacy clientConfig.exits
	// handed out with the activation (6 regions there, 2 of them in exits).
	mux.HandleFunc("/vpn/wg/regions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fa.mu.Lock()
		fail := fa.failRegions
		fa.mu.Unlock()
		if fail || r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"regions":[{"region":"usw","label":"美国西部","endpoint":"203.0.113.1:8443","default":"true"},{"region":"us","label":"美国","endpoint":"203.0.113.2:8443","default":"false"},{"region":"fra","label":"德国·法兰克福","endpoint":"203.0.113.3:8443","default":"false"}],"default":"usw"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return fa, srv
}

func (fa *fakeAccount) activateOrders() []string {
	fa.mu.Lock()
	defer fa.mu.Unlock()
	return append([]string(nil), fa.orders...)
}

// An account that bought nothing logs in on the free tier. The router used to send the
// placeholder "order-default" instead, which the paid-mode server rejects (ORDER_NOT_FOUND):
// no new user could ever get past the login card.
func TestLoginForAnAccountWithoutOrderUsesTheFreeTier(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)

	if _, err := activateAndSave(srv.URL, "g_test", "u@example.com", "", true, ""); err != nil {
		t.Fatalf("activateAndSave: %v", err)
	}
	if got := fa.activateOrders(); len(got) != 1 || got[0] != "" {
		t.Fatalf("activation orders = %q, want one request with an empty order", got)
	}
	s, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	if s.OrderID != "" || s.PlanID != "free" || !strings.HasPrefix(s.PlanUntil, "2026-12-11") {
		t.Fatalf("state after login: order=%q plan=%q until=%q", s.OrderID, s.PlanID, s.PlanUntil)
	}
	if st := buildStatus(); st.PlanID != "free" || st.PlanUntil != s.PlanUntil {
		t.Fatalf("status does not carry the plan: %+v", st)
	}
}

// A fresh login must not inherit the order of whichever account was logged in before.
func TestFreshLoginDoesNotInheritThePreviousOrder(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)
	old := &State{SvcBase: srv.URL, Token: "g_old", OrderID: "ord-old-account", Label: "old@example.com",
		DeviceID: "owrt-keep", DeviceName: "owrt-old"}
	if err := saveState(old); err != nil {
		t.Fatal(err)
	}

	if _, err := activateAndSave(srv.URL, "g_new", "new@example.com", "", true, ""); err != nil {
		t.Fatalf("activateAndSave: %v", err)
	}
	if got := fa.activateOrders(); len(got) != 1 || got[0] != "" {
		t.Fatalf("activation orders = %q, want the new account's own (empty) order", got)
	}
	s, _ := loadState()
	if s.OrderID != "" || s.Token != "g_new" || s.DeviceID != "owrt-keep" {
		t.Fatalf("state after the new login: order=%q token=%q device=%q", s.OrderID, s.Token, s.DeviceID)
	}
}

// Redeeming a code has to move this device to the plan it grants. The grant exists on the
// server as soon as the redeem succeeds; before this the device kept activating its old
// (free) order after a successful redeem.
func TestRedeemSwitchesThisDeviceToThePlan(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)
	if _, err := activateAndSave(srv.URL, "g_test", "u@example.com", "", true, ""); err != nil {
		t.Fatal(err)
	}

	out, ok := rpcDispatch("redeem", `{"code":"ABCD-EFGH-JKLM-NPQR"}`).(map[string]any)
	if !ok || out["ok"] != true || out["activated"] != true || out["planId"] != "month_100g" || fmt.Sprint(out["durationDays"]) != "30" {
		t.Fatalf("redeem result = %#v", out)
	}
	if got := fa.activateOrders(); len(got) != 2 || got[1] != "ord-redeem-1" {
		t.Fatalf("activation orders = %q, want the device re-activated with the redeemed order", got)
	}
	s, _ := loadState()
	if s.OrderID != "ord-redeem-1" || s.PlanID != "month_100g" || !strings.HasPrefix(s.PlanUntil, "2027-01-09") {
		t.Fatalf("state after redeem: order=%q plan=%q until=%q", s.OrderID, s.PlanID, s.PlanUntil)
	}
	if st := buildStatus(); st.PlanID != "month_100g" {
		t.Fatalf("status after redeem: plan=%q", st.PlanID)
	}
}

// The plan must not look lost when only the re-activation fails: the redeem itself worked.
func TestRedeemKeepsThePlanWhenReactivationFails(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)
	if _, err := activateAndSave(srv.URL, "g_test", "u@example.com", "", true, ""); err != nil {
		t.Fatal(err)
	}
	fa.failActivate = true

	out, ok := rpcDispatch("redeem", `{"code":"ABCD-EFGH-JKLM-NPQR"}`).(map[string]any)
	if !ok || out["ok"] != true || out["activated"] != false || !strings.Contains(out["warn"].(string), "没有刷新") {
		t.Fatalf("redeem result = %#v", out)
	}
	s, _ := loadState()
	if s.OrderID != "ord-redeem-1" {
		t.Fatalf("the redeemed order was not recorded: %q", s.OrderID)
	}
}

func TestRedeemErrorKeepsTheServerMessageAndTheState(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)
	fa.redeemErr = true
	if _, err := activateAndSave(srv.URL, "g_test", "u@example.com", "", true, ""); err != nil {
		t.Fatal(err)
	}

	out, ok := rpcDispatch("redeem", `{"code":"ABCD-EFGH-JKLM-NPQR"}`).(map[string]any)
	if !ok || out["ok"] != false || !strings.Contains(out["error"].(string), "激活码无效") {
		t.Fatalf("redeem result = %#v", out)
	}
	s, _ := loadState()
	if s.OrderID != "" {
		t.Fatalf("a failed redeem changed the order: %q", s.OrderID)
	}
}

// The console's plan portal is built from the pay command: the purchasable catalogue and
// where to go buy (straight into the bot's order flow).
func TestPayCommandGivesCatalogueAndPurchaseLink(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)
	if err := saveState(&State{SvcBase: srv.URL, Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t"}); err != nil {
		t.Fatal(err)
	}

	out, ok := rpcDispatch("pay", "").(map[string]any)
	if !ok || out["ok"] != true {
		t.Fatalf("pay result = %#v", out)
	}
	if out["buyUrl"] != "https://t.me/TailCoopBillingBot?start=buy" {
		t.Fatalf("buyUrl = %v", out["buyUrl"])
	}
	plans, _ := out["plans"].([]map[string]any)
	if len(plans) != 3 { // the free tier is not something anyone can buy
		t.Fatalf("plans = %#v", out["plans"])
	}
	day := plans[0]
	if day["planId"] != "day_10g" || day["name"] != "单日 10G" || day["price"] != "$1" || day["quota"] != "10GB" || day["period"] != "天" {
		t.Fatalf("day pass = %#v", day)
	}
	if plans[1]["period"] != "月" || plans[2]["period"] != "年" || plans[2]["price"] != "$10" {
		t.Fatalf("periods/prices = %#v", plans)
	}

	// No bot username configured: the group is where the user starts.
	fa.botUsername = ""
	out, _ = rpcDispatch("pay", "").(map[string]any)
	if out["buyUrl"] != "https://t.me/+tailcoopGroup" {
		t.Fatalf("buyUrl without a bot = %v", out["buyUrl"])
	}

	// Catalogue unreadable: the purchase link and the redeem box must still be there.
	fa.failPlans = true
	out, _ = rpcDispatch("pay", "").(map[string]any)
	if _, has := out["plansError"]; !has || out["buyUrl"] == nil {
		t.Fatalf("pay result without the catalogue = %#v", out)
	}
}

func TestPlanPeriodLabel(t *testing.T) {
	for days, want := range map[int]string{1: "天", 7: "天", 30: "月", 365: "年"} {
		if got := planPeriodLabel(days); got != want {
			t.Fatalf("planPeriodLabel(%d) = %q, want %q", days, got, want)
		}
	}
}

var wantTestRegions = []common.ExitEntry{{Region: "usw", Label: "美国西部"}, {Region: "us", Label: "美国"}, {Region: "fra", Label: "德国·法兰克福"}}

// The selector follows /vpn/wg/regions, not the legacy clientConfig.exits. On production the
// router was handed 2 exits for 6 regions, and once stored that list also made the other 4
// unselectable (regionAllowed).
func TestLoginStoresTheRegionListNotTheLegacyExits(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	fa, srv := newFakeAccount(t)

	if _, err := activateAndSave(srv.URL, "g_test", "u@example.com", "", true, ""); err != nil {
		t.Fatal(err)
	}
	s, _ := loadState()
	if !slices.Equal(s.Exits, wantTestRegions) || s.ExitRegion != "us" {
		t.Fatalf("exits after login = %+v (exitRegion %q), want the region list %+v", s.Exits, s.ExitRegion, wantTestRegions)
	}
	out, _ := rpcDispatch("regions", "").(map[string]any)
	if rs, _ := out["regions"].([]regionOut); len(rs) != 3 || rs[2].Code != "fra" || rs[2].Label != "德国·法兰克福" {
		t.Fatalf("regions rpc = %#v", out)
	}

	// Control plane unreachable: the list read before is kept.
	fa.failRegions = true
	if refreshExits(s) || !slices.Equal(s.Exits, wantTestRegions) {
		t.Fatalf("a failed refresh changed the list: %+v", s.Exits)
	}
}

// A device that logged in on an older build holds the legacy list; the next re-read replaces it.
func TestRefreshExitsReplacesTheLegacyList(t *testing.T) {
	t.Setenv("TAILCOOP_STATE_DIR", t.TempDir())
	_, srv := newFakeAccount(t)
	legacy := []common.ExitEntry{{Region: "us", Hostname: "hs-exitnode-us", Label: "美国"}}
	if err := saveState(&State{SvcBase: srv.URL, Token: "g_test", DeviceID: "owrt-t", DeviceName: "owrt-t", Exits: legacy}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := cliExit(nil, &buf); err != nil {
		t.Fatal(err)
	}
	if got := buf.String(); !strings.Contains(got, "fra — 德国·法兰克福") || strings.Count(got, "—") != 3 {
		t.Fatalf("exit list = %q", got)
	}
	s, _ := loadState()
	if !slices.Equal(s.Exits, wantTestRegions) {
		t.Fatalf("stored exits = %+v", s.Exits)
	}

	// Selecting one of the regions the legacy list did not have is what was refused before.
	s.PreferredRegion = ""
	_ = saveState(s)
	if !s.regionAllowed("fra") {
		t.Fatalf("fra must be selectable once the list follows the region list: %+v", s.Exits)
	}
}
