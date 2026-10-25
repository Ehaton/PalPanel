package legacy

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"repo.beanlab.tech/cfiaschetti/palpanel/internal/store"
)

const bom = "\xEF\xBB\xBF"

func TestImport(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) { os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	// Shapes as Windows PowerShell wrote them: BOMs, and single items without array brackets
	write("allowlist.json", bom+`{"enforce":true,"players":{"userId":"steam_1","name":"WiseOldBean","added":"2026-10-22"}}`)
	write("roles.json", bom+`{"admins":[{"playerId":"EC30E6A5000000000000000000000000","userId":"steam_1","name":"WiseOldBean","added":"2026-10-22"}]}`)
	write("players.json", bom+`[{"playerId":"EC30E6A5000000000000000000000000","userId":"steam_1","name":"WiseOldBean","names":"WiseOldBean","firstSeen":"2026-10-22T19:20:18","lastSeen":"2026-10-24T19:54:21","playMinutes":12.5,"sessions":2,"level":30,"buildings":null,"ping":20,"ip":"1.2.3.4","note":"me","banned":false},
		{"playerId":"user:steam_2","userId":"steam_2","name":"museonmute","names":["museonmute"],"firstSeen":null,"lastSeen":"2026-10-24T19:54:21","playMinutes":0,"sessions":0,"note":""}]`)
	write("player-events.log", "2026-10-24 19:00:00|joined|WiseOldBean|EC30E6A5000000000000000000000000\n")
	write("schedule.json", bom+`{"restart":{"enabled":true,"time":"05:00","warnMinutes":10,"backupFirst":true,"updateIfAvailable":true},"backup":{"enabled":true,"time":"04:00","keepDays":7,"nasPath":"\\\\192.168.1.171\\backups","nasUser":"pal"},"update":{"enabled":true,"time":"04:30","autoApply":false}}`)
	write("manual-mods.json", bom+`{"id":"Mod1","name":"Mod One","file":"Mod1.zip","types":"Pak","needs":[],"files":{"src":"Mod1_P.pak","dest":"C:\\x\\Mod1_P.pak"},"ignored":0,"enabled":true,"removed":false,"removeFiles":[],"note":"","added":"2026-10-22 21:11"}`)
	os.MkdirAll(filepath.Join(dir, "mod-store", "Mod1"), 0o755)
	os.WriteFile(filepath.Join(dir, "mod-store", "Mod1", "Mod1_P.pak"), []byte("pak"), 0o644)

	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	modStore := t.TempDir()
	rep, err := Import(ctx, dir, st, modStore)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Lines) < 6 {
		t.Fatalf("report: %v", rep.Lines)
	}
	if a, _ := st.ListAllow(ctx); len(a) != 1 || a[0].Name != "WiseOldBean" {
		t.Fatalf("allow = %+v", a)
	}
	var enforce bool
	st.GetJSON(ctx, "allowlist.enforce", &enforce)
	if !enforce {
		t.Fatal("enforcement not imported")
	}
	if a, _ := st.ListAdmins(ctx); len(a) != 1 {
		t.Fatalf("admins = %+v", a)
	}
	p, err := st.GetPlayer(ctx, "EC30E6A5000000000000000000000000")
	if err != nil || p.Sessions != 2 || p.Note != "me" || p.LastSeen == nil || len(p.Names) != 1 {
		t.Fatalf("player = %+v %v", p, err)
	}
	if seed, _ := st.GetPlayer(ctx, "user:steam_2"); seed.LastSeen != nil {
		t.Fatal("never-tracked records must not keep autosave times as last seen")
	}
	if m, err := st.GetManualMod(ctx, "Mod1"); err != nil || !m.Enabled || len(m.Types) != 1 || len(m.Files) != 1 {
		t.Fatalf("mod = %+v %v", m, err)
	}
	if b, _ := os.ReadFile(filepath.Join(modStore, "Mod1", "Mod1_P.pak")); string(b) != "pak" {
		t.Fatal("mod files not copied")
	}
	// Running it again must not duplicate anything
	Import(ctx, dir, st, modStore)
	if a, _ := st.ListAllow(ctx); len(a) != 1 {
		t.Fatal("re-import duplicated the allow list")
	}
}
