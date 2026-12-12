// Copyright (C) 2026 Junjun Zhang <dev@tailcoop.uk>
// SPDX-License-Identifier: GPL-2.0-only

package obfs

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// 黄金向量校验（只读；向量由 server/internal/obfs 生成）。三份 codec 拷贝必须逐字节一致。
// 向量在仓库根的 docs/plan/ 下。本包也会被导出进另一个模块（目录层级更浅），所以从本文件
// 所在目录逐级向上找，不写死相对层级。
const vectorsName = "docs/plan/obfs-test-vectors.json"

func vectorsPath() string {
	_, file, _, _ := runtime.Caller(0)
	d := filepath.Dir(file)
	for {
		p := filepath.Join(d, vectorsName)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		if filepath.Dir(d) == d {
			return p // 没找到：交给 ReadFile 报出最后尝试的路径
		}
		d = filepath.Dir(d)
	}
}

func TestGoldenVectors(t *testing.T) {
	raw, err := os.ReadFile(vectorsPath())
	if err != nil {
		t.Fatal(err)
	}
	var vs []struct {
		Name, PSKHex, SaltHex string
		Pad                   int
		PlainHex, CipherHex   string
	}
	if err := json.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) == 0 {
		t.Fatal("no vectors")
	}
	hx := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, v := range vs {
		c, err := New(hx(v.PSKHex))
		if err != nil {
			t.Fatal(err)
		}
		salt := [SaltLen]byte{}
		copy(salt[:], hx(v.SaltHex))
		ct, err := c.SealDeterministic(hx(v.PlainHex), salt, v.Pad)
		if err != nil {
			t.Fatalf("%s: %v", v.Name, err)
		}
		if hex.EncodeToString(ct) != v.CipherHex {
			t.Errorf("%s: ciphertext differs from golden vector — this copy is out of sync with server/internal/obfs", v.Name)
		}
		if got, err := c.Open(hx(v.CipherHex)); err != nil || hex.EncodeToString(got) != v.PlainHex {
			t.Errorf("%s: cannot open golden ciphertext: %v", v.Name, err)
		}
	}
}
