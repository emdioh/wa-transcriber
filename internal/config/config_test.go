package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenMissingGivesDefaults(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c := s.Get(); c.Transcription.Global || len(c.Transcription.Chats) != 0 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestUpdatePersistsAndReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, _ := Open(path)
	err := s.Update(func(c *Config) {
		c.Transcription.Global = true
		c.Transcription.Chats = map[string]bool{"a@s.whatsapp.net": false}
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600 (the file holds an API key)", info.Mode().Perm())
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c := again.Get()
	if !c.Transcription.Global || c.Transcription.Chats["a@s.whatsapp.net"] {
		t.Fatalf("reloaded = %+v", c)
	}
}

func TestGetReturnsCopy(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "config.json"))
	_ = s.Update(func(c *Config) { c.Transcription.Chats = map[string]bool{"x": true} })
	c := s.Get()
	c.Transcription.Chats["x"] = false
	if !s.Get().Transcription.Chats["x"] {
		t.Fatal("mutating a Get() copy changed the store")
	}
}

func TestEffective(t *testing.T) {
	tr := Transcription{Global: true, Chats: map[string]bool{"lid": false}}
	if tr.Effective("pn", "lid") {
		t.Fatal("override on the alternate key must win over global")
	}
	if !tr.Effective("other") {
		t.Fatal("no override: global applies")
	}
}

func TestReset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, _ := Open(path)
	_ = s.Update(func(c *Config) { c.Web.PasswordHash = "h" })
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("config file still exists")
	}
	if s.Get().Web.PasswordHash != "" {
		t.Fatal("in-memory config not reset")
	}
	if err := s.Reset(); err != nil {
		t.Fatal("second reset must be a no-op:", err)
	}
}

func TestUpdateDefaults(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	if c.UpdateCheck != "" || c.UpdateAuto {
		t.Fatalf("stored defaults = %q/%v, want empty/false", c.UpdateCheck, c.UpdateAuto)
	}
	none := func(string) string { return "" }
	if got := c.UpdateCheckMode(none); got != UpdateCheckOff {
		t.Fatalf("effective update_check = %q, want %q", got, UpdateCheckOff)
	}
	if c.UpdateAutoOn(none) {
		t.Fatal("effective update_auto must default to false")
	}
}

func TestUpdateFieldsPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, _ := Open(path)
	if err := s.Update(func(c *Config) {
		c.UpdateCheck = UpdateCheckDaily
		c.UpdateAuto = true
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"update_check": "daily"`, `"update_auto": true`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s not persisted:\n%s", want, data)
		}
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c := again.Get()
	if c.UpdateCheck != UpdateCheckDaily || !c.UpdateAuto {
		t.Fatalf("reloaded = %q/%v", c.UpdateCheck, c.UpdateAuto)
	}
	// Reset erases them with everything else.
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if c := s.Get(); c.UpdateCheck != "" || c.UpdateAuto {
		t.Fatalf("reset = %q/%v", c.UpdateCheck, c.UpdateAuto)
	}
}

func TestUpdateDefaultsAreOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, _ := Open(path)
	if err := s.Update(func(c *Config) { c.PublicURL = "http://x" }); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "update_") {
		t.Fatalf("defaults written to the file:\n%s", data)
	}
}

func TestUpdateEnvOverrides(t *testing.T) {
	c := Config{UpdateCheck: UpdateCheckOff, UpdateAuto: false}
	env := map[string]string{"WAT_UPDATE_CHECK": "Daily", "WAT_UPDATE_AUTO": "1"}
	getenv := func(k string) string { return env[k] }
	if got := c.UpdateCheckMode(getenv); got != UpdateCheckDaily {
		t.Fatalf("update_check = %q, want daily", got)
	}
	if !c.UpdateAutoOn(getenv) {
		t.Fatal("WAT_UPDATE_AUTO=1 ignored")
	}
	for _, v := range []string{"1", "true", "TRUE", " true "} {
		env["WAT_UPDATE_AUTO"] = v
		if !(Config{}).UpdateAutoOn(getenv) {
			t.Errorf("WAT_UPDATE_AUTO=%q not true", v)
		}
	}
	for _, v := range []string{"0", "false", "no"} {
		env["WAT_UPDATE_AUTO"] = v
		if (Config{UpdateAuto: true}).UpdateAutoOn(getenv) {
			t.Errorf("WAT_UPDATE_AUTO=%q must turn it off", v)
		}
	}
	// An unknown env value falls back to off instead of breaking the device.
	env["WAT_UPDATE_CHECK"] = "weekly"
	if got := (Config{UpdateCheck: UpdateCheckDaily}).UpdateCheckMode(getenv); got != UpdateCheckOff {
		t.Fatalf("unknown env update_check = %q, want off", got)
	}
	// Overrides are read-only: they never reach the file.
	path := filepath.Join(t.TempDir(), "config.json")
	s, _ := Open(path)
	if err := s.Update(func(c *Config) { c.UpdateCheck = UpdateCheckDaily }); err != nil {
		t.Fatal(err)
	}
	env = map[string]string{"WAT_UPDATE_CHECK": "off", "WAT_UPDATE_AUTO": "1"}
	if got := s.Get().UpdateCheckMode(getenv); got != UpdateCheckOff {
		t.Fatalf("env override not applied: %q", got)
	}
	if again, _ := Open(path); again.Get().UpdateCheck != UpdateCheckDaily || again.Get().UpdateAuto {
		t.Fatal("an env override was persisted to config.json")
	}
	if ov := EnvOverrides(getenv); ov["update_check"] != "WAT_UPDATE_CHECK" || ov["update_auto"] != "WAT_UPDATE_AUTO" {
		t.Fatalf("EnvOverrides = %v", ov)
	}
	if ov := EnvOverrides(func(string) string { return "" }); len(ov) != 0 {
		t.Fatalf("EnvOverrides with an empty environment = %v", ov)
	}
}

func TestUpdateCheckValidation(t *testing.T) {
	for _, valid := range []string{"", UpdateCheckOff, UpdateCheckDaily} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(`{"update_check":"`+valid+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err != nil {
			t.Fatalf("update_check=%q rejected: %v", valid, err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"update_check":"hourly"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "update_check") {
		t.Fatalf("unknown update_check accepted: %v", err)
	}
}

func TestNormalizeUpdateCheck(t *testing.T) {
	for in, want := range map[string]string{"": UpdateCheckOff, "off": UpdateCheckOff, "daily": UpdateCheckDaily, "Daily": UpdateCheckOff} {
		if got := NormalizeUpdateCheck(in); got != want {
			t.Errorf("NormalizeUpdateCheck(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAPPolicyPersistAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Get().APPolicy; got != "" {
		t.Fatalf("default APPolicy = %q, want empty", got)
	}
	// Empty default is omitted on disk.
	if err := s.Update(func(c *Config) { c.PublicURL = "http://x" }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "ap_policy") {
		t.Fatalf("empty ap_policy written to file:\n%s", data)
	}
	// Saving a policy persists and reloads across Open.
	for _, policy := range []string{APPolicyNever, APPolicyAlways, APPolicyAuto} {
		if err := s.Update(func(c *Config) { c.APPolicy = policy }); err != nil {
			t.Fatal(err)
		}
		again, err := Open(path)
		if err != nil {
			t.Fatalf("reload %q: %v", policy, err)
		}
		if got := again.Get().APPolicy; got != policy {
			t.Fatalf("reloaded APPolicy = %q, want %q", got, policy)
		}
	}
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if got := s.Get().APPolicy; got != "" {
		t.Fatalf("after reset APPolicy = %q, want empty", got)
	}
}

func TestAPPolicyValidation(t *testing.T) {
	for _, valid := range []string{"", APPolicyAuto, APPolicyAlways, APPolicyNever} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(`{"ap_policy":"`+valid+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err != nil {
			t.Fatalf("ap_policy=%q rejected: %v", valid, err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"ap_policy":"sometimes"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "ap_policy") {
		t.Fatalf("unknown ap_policy accepted: %v", err)
	}
}

func TestNormalizeAPPolicy(t *testing.T) {
	for in, want := range map[string]string{
		"":       APPolicyAuto,
		"auto":   APPolicyAuto,
		"always": APPolicyAlways,
		"never":  APPolicyNever,
		"Always": APPolicyAuto,
	} {
		if got := NormalizeAPPolicy(in); got != want {
			t.Errorf("NormalizeAPPolicy(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeliveryDefaultsAndEffective(t *testing.T) {
	tr := Transcription{}
	if got := tr.EffectiveDelivery("pn@s.whatsapp.net", "123@lid"); got != DeliveryChat {
		t.Fatalf("empty config EffectiveDelivery = %q, want %q", got, DeliveryChat)
	}
	tr.Delivery = DeliverySelf
	if got := tr.EffectiveDelivery("pn@s.whatsapp.net"); got != DeliverySelf {
		t.Fatalf("global self EffectiveDelivery = %q, want %q", got, DeliverySelf)
	}
	tr.ChatDelivery = map[string]string{
		"123@lid": DeliveryLocal,
		"pn2":     DeliveryChat,
	}
	if got := tr.EffectiveDelivery("pn@s.whatsapp.net", "123@lid"); got != DeliveryLocal {
		t.Fatalf("alt key override EffectiveDelivery = %q, want %q", got, DeliveryLocal)
	}
	if got := tr.EffectiveDelivery("pn2", "123@lid"); got != DeliveryChat {
		t.Fatalf("first matching key must win: got %q, want %q", got, DeliveryChat)
	}
	if got, ok := tr.DeliveryOverride("pn@s.whatsapp.net", "123@lid"); !ok || got != DeliveryLocal {
		t.Fatalf("DeliveryOverride = (%q, %v), want (%q, true)", got, ok, DeliveryLocal)
	}
	if got, ok := tr.DeliveryOverride("unknown"); ok || got != "" {
		t.Fatalf("DeliveryOverride(unknown) = (%q, %v), want (\"\", false)", got, ok)
	}
	// Unknown in-memory values normalize safely to DeliveryChat.
	if got := (Transcription{Delivery: "bogus"}).EffectiveDelivery("x"); got != DeliveryChat {
		t.Fatalf("bogus global EffectiveDelivery = %q, want %q", got, DeliveryChat)
	}
}

func TestDeliveryPersistReloadAndClone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Defaults omit delivery fields on disk.
	if err := s.Update(func(c *Config) { c.PublicURL = "http://x" }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "delivery") {
		t.Fatalf("empty delivery fields written to disk:\n%s", raw)
	}

	if err := s.Update(func(c *Config) {
		c.Transcription.Delivery = DeliverySelf
		c.Transcription.ChatDelivery = map[string]string{"a@s.whatsapp.net": DeliveryLocal}
	}); err != nil {
		t.Fatal(err)
	}

	// Get() returns a deep copy of ChatDelivery.
	cp := s.Get()
	cp.Transcription.ChatDelivery["a@s.whatsapp.net"] = DeliveryChat
	if got := s.Get().Transcription.ChatDelivery["a@s.whatsapp.net"]; got != DeliveryLocal {
		t.Fatalf("mutating Get() copy mutated store: %q", got)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := again.Get().Transcription
	if got.Delivery != DeliverySelf || got.ChatDelivery["a@s.whatsapp.net"] != DeliveryLocal {
		t.Fatalf("reloaded = %+v", got)
	}

	// OverriddenKeys combines Chats and ChatDelivery.
	_ = s.Update(func(c *Config) {
		c.Transcription.Chats = map[string]bool{"b@s.whatsapp.net": true}
	})
	keys := s.Get().Transcription.OverriddenKeys()
	if !keys["a@s.whatsapp.net"] || !keys["b@s.whatsapp.net"] || len(keys) != 2 {
		t.Fatalf("OverriddenKeys = %v", keys)
	}
}

func TestDeliveryValidation(t *testing.T) {
	for _, valid := range []string{"", DeliveryChat, DeliverySelf, DeliveryLocal} {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(`{"transcription":{"delivery":"`+valid+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path); err != nil {
			t.Fatalf("delivery=%q rejected: %v", valid, err)
		}
	}

	// Invalid global delivery in JSON.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"transcription":{"delivery":"email"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "transcription.delivery") {
		t.Fatalf("unknown delivery accepted on Open: %v", err)
	}

	// Invalid per-chat delivery in JSON.
	path2 := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path2, []byte(`{"transcription":{"chat_delivery":{"a@s.whatsapp.net":"sms"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path2); err == nil || !strings.Contains(err.Error(), "chat_delivery") {
		t.Fatalf("unknown chat_delivery accepted on Open: %v", err)
	}

	// Invalid values rejected in Update without mutating store.
	s, err := Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(c *Config) { c.Transcription.Delivery = "bogus" }); err == nil {
		t.Fatal("Update accepted invalid global delivery")
	}
	if s.Get().Transcription.Delivery != "" {
		t.Fatalf("failed Update mutated store: %q", s.Get().Transcription.Delivery)
	}
	if err := s.Update(func(c *Config) {
		c.Transcription.ChatDelivery = map[string]string{"x": "bogus"}
	}); err == nil {
		t.Fatal("Update accepted invalid chat_delivery")
	}
	if len(s.Get().Transcription.ChatDelivery) != 0 {
		t.Fatalf("failed Update mutated chat_delivery: %v", s.Get().Transcription.ChatDelivery)
	}
}
