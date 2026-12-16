// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

// Package common holds the platform-agnostic core of the TailCoop clients
// (Linux/Windows/Android): the /vpn/activate contract parsing, device-code
// login, WireGuard config assembly (wgconfig/wgbind/obfs) and shared helpers.
// Platform mains only define their CLI/UI surface.
package common

import (
	"encoding/json"
	"fmt"
	"time"
)

// ClientConfig is the connection config the business backend hands down
// with an activation (contract §3, top-level required field).
// Exits is the P4-1r multi-region candidate list (optional): entries carry
// MagicDNS hostnames, which also solves exit-node ts-IP drift. When absent
// the client falls back to ExitNode (backward compatible).
type ClientConfig struct {
	LoginServer string `json:"loginServer"`
	ExitNode    string `json:"exitNode"`
	AcceptDNS   bool   `json:"acceptDns"`
	// ExitRegion 默认出口（ExitNode）所在区域码（hk/sg/us…），仅当默认出口在管理端出口映射里带区域码时下发
	// （契约 2026-11-27 增补）。状态行地区以此为准，客户端不再按 tailnet IP 猜地区。
	ExitRegion string      `json:"exitRegion,omitempty"`
	Exits      []ExitEntry `json:"exits,omitempty"`
}

// ExitEntry is one exit candidate (region code + MagicDNS hostname, both
// handed down by the server; the client never invents these).
type ExitEntry struct {
	Region   string `json:"region"`
	Hostname string `json:"hostname"`
	// Label is an optional display name (e.g. from /vpn/regions); empty → RegionLabel(Region).
	Label string `json:"label,omitempty"`
	// LabelEN is the English display name the service sent next to Label (empty on a service
	// that sends none: RegionLabelIn then falls back to the built-in name of the code).
	LabelEN string `json:"labelEn,omitempty"`
}

// Activation is the contract §3 activation object (one-shot ephemeral key).
type Activation struct {
	Key          string    `json:"key"`
	KeyExpiresAt time.Time `json:"keyExpiresAt"`
	Replayed     bool      `json:"replayed"`
	KeyVersion   int       `json:"keyVersion"`
}

type Entitlement struct {
	PlanID     string    `json:"planId"`
	Status     string    `json:"status"`
	ValidUntil time.Time `json:"validUntil"`
}

// ActivateResponse mirrors ActivateResponse (server/api-contract.md §3):
// clientConfig and entitlement are TOP-LEVEL siblings of activation - the
// schema and both §3 examples agree on this. The initial P3.1 bug (reviewed)
// was a misreading of the example indentation as nested.
type ActivateResponse struct {
	OrderID      string       `json:"orderId"`
	Activation   Activation   `json:"activation"`
	ClientConfig ClientConfig `json:"clientConfig"`
	Entitlement  *Entitlement `json:"entitlement,omitempty"`
}

// ParseActivateResponse extracts the auth key and client config from a
// POST /vpn/activate response body. clientConfig is a top-level required
// field (schema and §3 examples); a payload lacking it is rejected - the
// nested form is malformed, not a supported variant.
func ParseActivateResponse(raw []byte) (*ActivateResponse, ClientConfig, error) {
	ar := new(ActivateResponse)
	if err := json.Unmarshal(raw, ar); err != nil {
		return nil, ClientConfig{}, fmt.Errorf("parse activate response: %w", err)
	}
	if ar.Activation.Key == "" {
		return nil, ClientConfig{}, fmt.Errorf("activation.key is empty")
	}
	if ar.ClientConfig.LoginServer == "" && ar.ClientConfig.ExitNode == "" && len(ar.ClientConfig.Exits) == 0 {
		return nil, ClientConfig{}, fmt.Errorf("clientConfig missing (top-level required field, contract §3)")
	}
	return ar, ar.ClientConfig, nil
}
