// dualrealm_config_test.go models.dual_realm_entries 配置层语义（缺省/解析/热生效）。
//
// 缺省方向是本键的核心约束：**false 必须与加本键前逐字节一致**（多输出一条带域前缀
// 的副本是用户显式打开的行为变更）。故「键缺席 → false」与「面板保存 → 立即生效」
// 两条都要锁死——后者锁的是 main.go 的热应用接线，缺了它配置照样落盘、面板照样提示
// "已保存"，但 /v1/models 仍是旧形态（issue #17 描述过的「静默不生效」失效模式）。
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/livecfg"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/scheduler"
	"github.com/linguo2625469/workbuddy2api-panel/internal/server"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestDualRealmEntriesConfigDefault 键缺席 → false；显式 true → true。
func TestDualRealmEntriesConfigDefault(t *testing.T) {
	if got := Default().Models.DualRealmEntries; got {
		t.Errorf("Default().Models.DualRealmEntries=%v want false（缺省必须与改动前一致）", got)
	}
	c, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Models.DualRealmEntries {
		t.Errorf("空配置 DualRealmEntries=%v want false", c.Models.DualRealmEntries)
	}
	c, err = ParseConfig([]byte(`{"models":{"dual_realm_entries":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Models.DualRealmEntries {
		t.Error("显式 true 未被解析（json tag 写错了？）")
	}
	// 与既有键共存时不得互相覆盖。
	c, err = ParseConfig([]byte(`{"models":{"strip_realm_prefix":true,"realm_precedence":"cn","dual_realm_entries":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Models.DualRealmEntries || !c.Models.StripRealmPrefix || c.Models.RealmPrecedence != "cn" {
		t.Errorf("共存解析出错: dual=%v strip=%v precedence=%q",
			c.Models.DualRealmEntries, c.Models.StripRealmPrefix, c.Models.RealmPrecedence)
	}
}

// TestSaveConfigAppliesDualRealmEntriesHot 面板保存 models.dual_realm_entries 必须即时生效。
func TestSaveConfigAppliesDualRealmEntriesHot(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"models":{"strip_realm_prefix":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	up := &upstream.Client{}
	sch := scheduler.New(scheduler.Config{Pool: p, Upstream: up})
	live := livecfg.New(livecfg.Snapshot{})

	// 起始状态：关。
	server.SetDualRealmEntries(false)
	if server.DualRealmEntriesEnabled() {
		t.Fatal("前置状态应为关")
	}

	// 打开 → 必须立即读到 true（未接线时仍是 false）。
	if _, err := saveConfig([]byte(`{"models":{"dual_realm_entries":true}}`),
		cfgPath, live, p, up, sch, nil, nil); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	if !server.DualRealmEntriesEnabled() {
		t.Error("保存 dual_realm_entries=true 后开关仍为关（热应用未接线？）")
	}

	// 落盘复核：配置文件里确实写进去了（不是只改了内存）。
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !containsJSONKey(raw, "dual_realm_entries") {
		t.Errorf("config.json 未落盘该键: %s", raw)
	}

	// 关回去 → 同样即时生效。
	if _, err := saveConfig([]byte(`{"models":{"dual_realm_entries":false}}`),
		cfgPath, live, p, up, sch, nil, nil); err != nil {
		t.Fatalf("saveConfig(false): %v", err)
	}
	if server.DualRealmEntriesEnabled() {
		t.Error("保存 false 后开关仍为开（热应用未接线？）")
	}
	// 收尾：避免包级原子量影响同包其它用例。
	server.SetDualRealmEntries(false)
}

func containsJSONKey(raw []byte, key string) bool {
	for i := 0; i+len(key) <= len(raw); i++ {
		if string(raw[i:i+len(key)]) == key {
			return true
		}
	}
	return false
}

// TestRealmNameSuffixConfig models.realm_name_suffix 配置层语义：缺省关、三档归一化
// （含大小写/空白/别名）、非法值回落关。
func TestRealmNameSuffixConfig(t *testing.T) {
	if got := Default().Models.RealmNameSuffix; got != "" {
		t.Errorf("Default().Models.RealmNameSuffix=%q want \"\"（缺省必须与改动前一致）", got)
	}
	cases := map[string]string{
		"":        "",
		"off":     "",
		"global":  "global",
		"GLOBAL":  "global",
		"  all  ": "all",
		"both":    "all",
		"garbage": "",
	}
	for raw, want := range cases {
		c, err := ParseConfig([]byte(`{"models":{"realm_name_suffix":"` + raw + `"}}`))
		if err != nil {
			t.Fatalf("ParseConfig(%q): %v", raw, err)
		}
		if c.Models.RealmNameSuffix != want {
			t.Errorf("realm_name_suffix=%q 归一化后=%q want %q", raw, c.Models.RealmNameSuffix, want)
		}
	}
}

// TestSaveConfigAppliesRealmNameSuffixHot 面板保存 models.realm_name_suffix 必须即时生效。
func TestSaveConfigAppliesRealmNameSuffixHot(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := pool.New("")
	up := &upstream.Client{}
	sch := scheduler.New(scheduler.Config{Pool: p, Upstream: up})
	live := livecfg.New(livecfg.Snapshot{})

	server.SetRealmNameSuffix("")
	if _, err := saveConfig([]byte(`{"models":{"realm_name_suffix":"global"}}`),
		cfgPath, live, p, up, sch, nil, nil); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	if got := server.RealmNameSuffixMode(); got != "global" {
		t.Errorf("保存后档位=%q want global（热应用未接线？）", got)
	}
	// 关回去也要即时生效。
	if _, err := saveConfig([]byte(`{"models":{"realm_name_suffix":""}}`),
		cfgPath, live, p, up, sch, nil, nil); err != nil {
		t.Fatalf("saveConfig(off): %v", err)
	}
	if got := server.RealmNameSuffixMode(); got != "" {
		t.Errorf("保存空档后=%q want \"\"", got)
	}
}
