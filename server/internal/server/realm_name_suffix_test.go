package server

import (
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestNormalizeRealmNameSuffix 三档归一化 + 非法值回落关（纯展示开关，静默失败
// 的方向必须是"与改动前一致"）。
func TestNormalizeRealmNameSuffix(t *testing.T) {
	cases := map[string]string{
		"":         "",
		"  ":       "",
		"off":      "",
		"none":     "",
		"no":       "",
		"global":   "global",
		" GLOBAL ": "global",
		"intl":     "global",
		"all":      "all",
		"Both":     "all",
		"every":    "all",
		"cn":       "", // 只标国内版没有语义（缺省优先域本就是国内时全是"国内版"，纯噪音）
		"garbage":  "",
	}
	for in, want := range cases {
		if got := NormalizeRealmNameSuffix(in); got != want {
			t.Errorf("NormalizeRealmNameSuffix(%q)=%q want %q", in, got, want)
		}
	}
}

func realmSuffixHandler(t *testing.T, mode string) *Handler {
	t.Helper()
	withGlobalEnabled(t)
	resetDynamicModelsCache() // 包级目录缓存跨用例残留，见 dualRealmHandler 注释
	p := pool.New("")
	p.Add(&auth.Auth{UID: "c1", Domain: "www.codebuddy.cn", AccessToken: "tok-cn"})
	p.Add(&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "tok-gl"})
	h := NewHandler(Config{
		Pool: p, Upstream: stubDualRealmUpstream(t),
		GlobalEnabled: true, StripRealmPrefix: true, RealmPrecedence: "global",
		HiddenModels:    upstream.ResolveHiddenModels(nil),
		RealmNameSuffix: mode,
	})
	t.Cleanup(func() { SetRealmNameSuffix("") }) // 包级原子量收尾，避免影响同包其它用例
	return h
}

// TestRealmNameSuffixOffByDefault 缺省不加任何域标识（与改动前逐字节一致）。
func TestRealmNameSuffixOffByDefault(t *testing.T) {
	h := realmSuffixHandler(t, "")
	for _, m := range h.modelList() {
		name, _ := m["name"].(string)
		if strings.Contains(name, "国际版") || strings.Contains(name, "国内版") {
			t.Errorf("缺省不该出现域标识: id=%v name=%q", m["id"], name)
		}
	}
}

// TestRealmNameSuffixGlobalOnly 档位 global：只给国际版条目加「· 国际版」，
// 国内版条目原样——正好覆盖用户「给所有国际模型加国际版后缀」的诉求。
func TestRealmNameSuffixGlobalOnly(t *testing.T) {
	h := realmSuffixHandler(t, "global")
	by := idsByName(h.modelList())

	// gpt-only 只在国际版：必须带标识。
	if name, _ := by["gpt-only"]["name"].(string); !strings.HasSuffix(name, " · 国际版") {
		t.Errorf("国际版独有模型应带「· 国际版」: %q", name)
	}
	// cn-only 只在国内版：不该带（本档位只标国际）。
	if name, _ := by["cn-only"]["name"].(string); strings.Contains(name, "国际版") {
		t.Errorf("国内版独有模型不该带国际标识: %q", name)
	}
	// 两域共有、裸名归优先域 global → 带国际标识。
	if name, _ := by["shared-model"]["name"].(string); !strings.HasSuffix(name, " · 国际版") {
		t.Errorf("两域共有的裸名条目归 global，应带「· 国际版」: %q", name)
	}
	// id 一律不变（纯展示项）。
	for _, id := range []string{"gpt-only", "cn-only", "shared-model"} {
		if _, ok := by[id]; !ok {
			t.Errorf("id=%q 被改动（域标识只该改 name）", id)
		}
	}
}

// TestRealmNameSuffixAll 档位 all：国内/国际各标各的。
func TestRealmNameSuffixAll(t *testing.T) {
	h := realmSuffixHandler(t, "all")
	by := idsByName(h.modelList())
	if name, _ := by["gpt-only"]["name"].(string); !strings.HasSuffix(name, " · 国际版") {
		t.Errorf("国际版条目: %q", name)
	}
	if name, _ := by["cn-only"]["name"].(string); !strings.HasSuffix(name, " · 国内版") {
		t.Errorf("国内版条目: %q", name)
	}
}

// TestRealmNameSuffixIdempotentWithDualEntries 两个开关同时打开时不得叠加成
// 「· 国际版 · 国际版」——双域副本自带标识，withRealmSuffix 必须幂等。
func TestRealmNameSuffixIdempotentWithDualEntries(t *testing.T) {
	withGlobalEnabled(t)
	p := pool.New("")
	p.Add(&auth.Auth{UID: "c1", Domain: "www.codebuddy.cn", AccessToken: "tok-cn"})
	p.Add(&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "tok-gl"})
	h := NewHandler(Config{
		Pool: p, Upstream: stubDualRealmUpstream(t),
		GlobalEnabled: true, StripRealmPrefix: true, RealmPrecedence: "global",
		HiddenModels:     upstream.ResolveHiddenModels(nil),
		DualRealmEntries: true,
		RealmNameSuffix:  "all",
	})
	t.Cleanup(func() { SetRealmNameSuffix("") })

	by := idsByName(h.modelList())
	dup, ok := by["cn:shared-model"]
	if !ok {
		t.Fatalf("缺 cn:shared-model 副本")
	}
	name, _ := dup["name"].(string)
	if strings.Count(name, "国内版") != 1 {
		t.Errorf("副本 name=%q 标识应恰好一次（不得叠加）", name)
	}
	if n, _ := by["shared-model"]["name"].(string); strings.Count(n, "国际版") != 1 {
		t.Errorf("裸名 name=%q 标识应恰好一次", n)
	}
}

// TestRealmNameSuffixDoesNotPolluteCache 在缓存共享条目上加标识不得改到缓存本身
// （withRealmSuffix 必须返回副本）：先按 all 组装一次，再按关档位组装，后者不得
// 继承标识。
func TestRealmNameSuffixDoesNotPolluteCache(t *testing.T) {
	h := realmSuffixHandler(t, "all")
	_ = h.modelList() // 第一轮：加标识
	SetRealmNameSuffix("")
	for _, m := range h.modelList() { // 第二轮：不加标识
		if name, _ := m["name"].(string); strings.Contains(name, "国际版") || strings.Contains(name, "国内版") {
			t.Errorf("缓存被污染：关档位后仍出现标识 id=%v name=%q", m["id"], name)
		}
	}
}
