package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// stubDualRealmUpstream 一个两域都能拉的假上游：同一个 id 在两域给**不同倍率**
// （模拟线上 deepseek-v4.1-flash 国内 ×0.11 / 国际 ×0.00），另有一个仅国际版的 id。
func stubDualRealmUpstream(t *testing.T) *upstream.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/v3/config"):
			// 两域的 /v3/config 都返回空表（fail-soft：不影响目录本身）。
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[]}}`))
		case strings.HasSuffix(r.URL.Path, "/v2/enterprises/personal/models"):
			// 国际版：shared 模型 ×0.00 + 国际版独有 gpt-only。
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[
				{"id":"shared-model","maxInputTokens":1000000,"maxOutputTokens":128000,"credits":"x0.00"},
				{"id":"gpt-only","maxInputTokens":200000,"maxOutputTokens":64000,"credits":"x1.50"}
			]}}`))
		case strings.HasSuffix(r.URL.Path, "/console/enterprises/personal/models"):
			// 国内版：同一个 shared 模型 ×0.11 + 国内版独有 cn-only。
			_, _ = w.Write([]byte(`{"code":0,"data":{"models":[
				{"id":"shared-model","maxInputTokens":1000000,"maxOutputTokens":128000,"credits":"x0.11"},
				{"id":"cn-only","maxInputTokens":256000,"maxOutputTokens":32000,"credits":"x0.08"}
			]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	up := upstream.New()
	up.ChatBaseCN = srv.URL
	up.BillingBaseCN = srv.URL
	up.ChatBaseGlobal = srv.URL
	up.BillingBaseGlobal = srv.URL
	up.GlobalEnabled = true
	return up
}

func dualRealmHandler(t *testing.T, dual bool) *Handler {
	t.Helper()
	withGlobalEnabled(t)
	// 包级 CN 目录缓存（dynamicModelsCache）会在用例间残留：不复位就会拿到
	// 上一个用例的假上游数据，断言随之漂移。
	resetDynamicModelsCache()
	p := pool.New("")
	p.Add(&auth.Auth{UID: "c1", Domain: "www.codebuddy.cn", AccessToken: "tok-cn"})
	p.Add(&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "tok-gl"})
	return NewHandler(Config{
		Pool: p, Upstream: stubDualRealmUpstream(t),
		GlobalEnabled: true, StripRealmPrefix: true, RealmPrecedence: "global",
		HiddenModels:     upstream.ResolveHiddenModels(nil),
		PinnedModels:     nil,
		DualRealmEntries: dual,
	})
}

func idsByName(list []map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(list))
	for _, m := range list {
		if id, _ := m["id"].(string); id != "" {
			out[id] = m
		}
	}
	return out
}

// TestDualRealmEntriesOffByDefault 缺省（开关关）两域同名模型只出一条，id 为裸名，
// 与改动前逐字节一致——这是"缺省方向保持旧行为"的锚点。
func TestDualRealmEntriesOffByDefault(t *testing.T) {
	h := dualRealmHandler(t, false)
	list := h.modelList()
	by := idsByName(list)
	if _, ok := by["shared-model"]; !ok {
		t.Fatalf("缺 shared-model 裸名条目: %v", list)
	}
	if _, ok := by["cn:shared-model"]; ok {
		t.Fatalf("开关关闭时不得输出 cn: 副本: %v", list)
	}
	if _, ok := by["global:shared-model"]; ok {
		t.Fatalf("开关关闭时不得输出 global: 副本: %v", list)
	}
	// 裸名取优先域（global）那一份：×0.00。
	if name, _ := by["shared-model"]["name"].(string); !strings.Contains(name, "0.00") {
		t.Errorf("裸名应为优先域(global)牌价 ×0.00，实际 name=%q", name)
	}
}

// TestDualRealmEntriesOnAddsPrefixedCopy 开关打开后，两域共有的模型多出一条带
// 显式域前缀的副本（这里是 cn:，因为优先域是 global），name 标「国内版」，
// 且副本的 id 正是网关入站能解析的写法。
func TestDualRealmEntriesOnAddsPrefixedCopy(t *testing.T) {
	h := dualRealmHandler(t, true)
	list := h.modelList()
	by := idsByName(list)

	bare, ok := by["shared-model"]
	if !ok {
		t.Fatalf("缺裸名条目: %v", list)
	}
	if name, _ := bare["name"].(string); !strings.Contains(name, "0.00") {
		t.Errorf("裸名仍应保留优先域(global)牌价，实际 name=%q", name)
	}

	dup, ok := by["cn:shared-model"]
	if !ok {
		t.Fatalf("开关打开后缺 cn:shared-model 副本: %v", list)
	}
	name, _ := dup["name"].(string)
	if !strings.Contains(name, "国内版") {
		t.Errorf("副本 name 应标「国内版」: %q", name)
	}
	if !strings.Contains(name, "0.11") {
		t.Errorf("副本应带国内版牌价 ×0.11: %q", name)
	}
	if c, _ := dup["credits"].(string); c != "x0.11" {
		t.Errorf("副本 credits=%q want x0.11（该域牌价）", c)
	}

	// 只在一个域出现的模型不该产生副本（没有"另一份价"可给）。
	if _, ok := by["cn:cn-only"]; ok {
		t.Errorf("国内版独有模型不应产生副本: %v", list)
	}
	if _, ok := by["global:gpt-only"]; ok {
		t.Errorf("国际版独有模型不应产生副本: %v", list)
	}
	// 入站解析自检：副本 id 必须能被 splitRealmPrefix 正确拆成 (cn, shared-model)。
	if realm, bareID, ok := splitRealmPrefix("cn:shared-model"); !ok || realm != "cn" || bareID != "shared-model" {
		t.Errorf("副本 id 无法被入站解析: realm=%q bare=%q ok=%v", realm, bareID, ok)
	}
}

// TestDualRealmEntriesWithPrefixedIDs 关掉 strip_realm_prefix（每条已带前缀）时
// 仍要给出另一域的副本——改动前 cn:<共有模型> 是**拿不到**的，正好是本开关补的洞；
// 同时断言没有任何 id 出现两次。
func TestDualRealmEntriesWithPrefixedIDs(t *testing.T) {
	withGlobalEnabled(t)
	p := pool.New("")
	p.Add(&auth.Auth{UID: "c1", Domain: "www.codebuddy.cn", AccessToken: "tok-cn"})
	p.Add(&auth.Auth{UID: "g1", Domain: "www.workbuddy.ai", AccessToken: "tok-gl"})
	h := NewHandler(Config{
		Pool: p, Upstream: stubDualRealmUpstream(t),
		GlobalEnabled: true, StripRealmPrefix: false, RealmPrecedence: "global",
		HiddenModels:     upstream.ResolveHiddenModels(nil),
		DualRealmEntries: true,
	})
	seen := map[string]int{}
	for _, m := range h.modelList() {
		id, _ := m["id"].(string)
		seen[id]++
	}
	for id, n := range seen {
		if n > 1 {
			t.Errorf("id=%q 出现 %d 次（strip_realm_prefix=false 时不得再追加副本）", id, n)
		}
	}
	// strip_realm_prefix=false 时，改动前 cn:shared-model **根本拿不到**（去重只留
	// 优先域那一份）。开关打开后两域各一条，正是本开关要补的洞。
	if seen["global:shared-model"] != 1 {
		t.Errorf("缺 global:shared-model（优先域那条）: %v", seen)
	}
	if seen["cn:shared-model"] != 1 {
		t.Errorf("缺 cn:shared-model（另一域副本）: %v", seen)
	}
}

// TestModelListHTTPDualRealmEnvelope 走 HTTP 层（GET /v1/models）复核**最终 JSON 形态**：
// 顶层仍是 OpenAI 的 {"object":"list","data":[...]}（客户端解析契约不变），副本条目带
// 该域 credits 与「· 国内版」后缀，裸名条目保持原样。顺带覆盖新增的诊断日志行。
func TestModelListHTTPDualRealmEnvelope(t *testing.T) {
	h := dualRealmHandler(t, true)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Object string           `json:"object"`
		Data   []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Object != "list" {
		t.Errorf("object=%q want list（OpenAI 契约）", env.Object)
	}
	var bare, dup map[string]any
	for _, m := range env.Data {
		switch m["id"] {
		case "shared-model":
			bare = m
		case "cn:shared-model":
			dup = m
		}
	}
	if bare == nil || dup == nil {
		t.Fatalf("缺条目：bare=%v dup=%v（共 %d 条）", bare != nil, dup != nil, len(env.Data))
	}
	if c, _ := dup["credits"].(string); c != "x0.11" {
		t.Errorf("副本 credits=%q want x0.11", c)
	}
	if n, _ := dup["name"].(string); !strings.Contains(n, "国内版") {
		t.Errorf("副本 name=%q 应含「国内版」", n)
	}
	if n, _ := bare["name"].(string); strings.Contains(n, "国内版") {
		t.Errorf("裸名 name=%q 不该带域标识（老客户端展示口径不变）", n)
	}
}
