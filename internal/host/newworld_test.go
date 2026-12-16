package host

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// startSpy records server.properties as the server starts, and calls the same as a fake runner.
type startSpy struct {
	healthRunner
	file    string
	atStart string
	onStart func() // called as the server starts, to make the files a real server would write
}

func (r *startSpy) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	if strings.HasSuffix(name+" "+strings.Join(args, " "), " up -d") {
		if r.onStart != nil {
			r.onStart()
		}
		if r.file != "" {
			b, _ := os.ReadFile(r.file)
			r.atStart = string(b)
		}
	}
	return r.healthRunner.Run(ctx, dir, name, args...)
}

// newWorldSetup is a running pack on world "world", with its settings recorded, a fake
// RCON server that answers replies, and a server.properties with generation settings.
func newWorldSetup(t *testing.T, replies map[string][]string) (*Host, *startSpy, string) {
	t.Helper()
	return newWorldSetupRecording(t, replies, nil)
}

// newWorldSetupRecording is newWorldSetup with record called for each RCON command.
func newWorldSetupRecording(t *testing.T, replies map[string][]string, record func(string)) (*Host, *startSpy, string) {
	t.Helper()
	root := t.TempDir()
	cfg := DefaultConfig(root)
	cfg.RCONPort = fakeRCONRecording(t, "secret", replies, record)
	spy := &startSpy{}
	h := &Host{Cfg: cfg, Runner: spy}
	writeFile(t, filepath.Join(root, "rcon.password"), "secret\n")
	if err := SaveState(h.stateFile(), State{PackID: "xgcqe8qo", Version: 2,
		Env: map[string]string{"TYPE": "NEOFORGE", "VERSION": "1.21.1", "NEOFORGE_VERSION": "21.1.268"}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "compose.yaml"), "x")
	writeFile(t, filepath.Join(root, "data", "world", "level.dat"), "lvl")
	writeFile(t, filepath.Join(root, "data", "world", "region", "r.0.0.mca"), "region")
	writeFile(t, propertiesFile(h), "level-name=world\nlevel-seed=old\nlevel-type=minecraft:amplified\n"+
		"generator-settings={\"x\":1}\ngenerate-structures=false\nhardcore=false\ndifficulty=hard\ngamemode=survival\n")
	spy.file = propertiesFile(h)

	old := rconRetryWait
	rconRetryWait = 0
	t.Cleanup(func() { rconRetryWait = old })
	return h, spy, root
}

// swapDatapackClient makes datapack downloads use a test server's client.
func swapDatapackClient(t *testing.T, srv *httptest.Server) {
	t.Helper()
	old := datapackClient
	datapackClient = srv.Client()
	t.Cleanup(func() { datapackClient = old })
}

func parseProps(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		if k, v, ok := splitProperty(line); ok {
			out[k] = v
		}
	}
	return out
}

func TestNewWorldSpecValidate(t *testing.T) {
	yes := true
	good := NewWorldSpec{
		Name: "Skyblock", Seed: "123", LevelType: "minecraft:flat", GeneratorSettings: "{}",
		GenerateStructures: &yes, Difficulty: "hard", Gamemode: "creative", MaxWorldSize: 1000,
		GameRules: map[string]string{"keepInventory": "true", "randomTickSpeed": "10", "playersSleepingPercentage": "0"},
		Datapacks: []string{"https://example.com/packs/a.ZIP", "https://example.com/b.zip?x=1"},
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("good spec: %v", err)
	}
	blank := NewWorldSpec{Name: "Plain"}
	if err := blank.Validate(); err != nil || blank.LevelType != "minecraft:normal" {
		t.Errorf("blank spec: err %v, level type %q", err, blank.LevelType)
	}

	mutate := func(f func(*NewWorldSpec)) NewWorldSpec {
		s := good
		s.GameRules = map[string]string{}
		for k, v := range good.GameRules {
			s.GameRules[k] = v
		}
		s.Datapacks = append([]string(nil), good.Datapacks...)
		f(&s)
		return s
	}
	cases := map[string]NewWorldSpec{
		"bad name":          mutate(func(s *NewWorldSpec) { s.Name = "../escape" }),
		"seed newline":      mutate(func(s *NewWorldSpec) { s.Seed = "1\n2" }),
		"seed too long":     mutate(func(s *NewWorldSpec) { s.Seed = strings.Repeat("1", 65) }),
		"bad level type":    mutate(func(s *NewWorldSpec) { s.LevelType = "Bad Type!" }),
		"generator newline": mutate(func(s *NewWorldSpec) { s.GeneratorSettings = "a\r\nb" }),
		"bad difficulty":    mutate(func(s *NewWorldSpec) { s.Difficulty = "nightmare" }),
		"bad gamemode":      mutate(func(s *NewWorldSpec) { s.Gamemode = "godmode" }),
		"max size too big":  mutate(func(s *NewWorldSpec) { s.MaxWorldSize = 29999985 }),
		"max size negative": mutate(func(s *NewWorldSpec) { s.MaxWorldSize = -1 }),
		"unknown rule":      mutate(func(s *NewWorldSpec) { s.GameRules = map[string]string{"doFoo": "true"} }),
		"bool rule value":   mutate(func(s *NewWorldSpec) { s.GameRules = map[string]string{"keepInventory": "yes"} }),
		"int rule range":    mutate(func(s *NewWorldSpec) { s.GameRules = map[string]string{"randomTickSpeed": "5000"} }),
		"int rule text":     mutate(func(s *NewWorldSpec) { s.GameRules = map[string]string{"spawnRadius": "ten"} }),
		"http datapack":     mutate(func(s *NewWorldSpec) { s.Datapacks = []string{"http://example.com/a.zip"} }),
		"not a zip":         mutate(func(s *NewWorldSpec) { s.Datapacks = []string{"https://example.com/a.tar.gz"} }),
		"userinfo":          mutate(func(s *NewWorldSpec) { s.Datapacks = []string{"https://user:pw@example.com/a.zip"} }),
		"too many packs": mutate(func(s *NewWorldSpec) {
			s.Datapacks = nil
			for i := 0; i < 11; i++ {
				s.Datapacks = append(s.Datapacks, "https://example.com/a.zip")
			}
		}),
	}
	for what, spec := range cases {
		if err := spec.Validate(); err == nil {
			t.Errorf("%s: want error", what)
		}
	}
}

func TestDatapackFileNames(t *testing.T) {
	used := map[string]bool{}
	got := []string{
		datapackFileName("https://example.com/a/Fancy%20Pack.ZIP", used),
		datapackFileName("https://example.com/b/Fancy.zip", used),
		datapackFileName("https://example.com/c/Fancy.zip", used),
	}
	want := []string{"Fancy_Pack.zip", "Fancy.zip", "2-Fancy.zip"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("name %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestNewWorldOptions(t *testing.T) {
	h, _, _ := newWorldSetup(t, nil)
	opts := h.NewWorldOptions()
	if opts["difficulty"] != "hard" || opts["gamemode"] != "survival" {
		t.Errorf("current settings = %v / %v", opts["difficulty"], opts["gamemode"])
	}
	empty := &Host{Cfg: DefaultConfig(t.TempDir())}
	if o := empty.NewWorldOptions(); o["difficulty"] != "" || o["gamemode"] != "" {
		t.Errorf("without server.properties: %v", o)
	}
}

func TestRefuseLocalAddress(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "10.1.2.3:443", "192.168.1.5:443", "169.254.1.1:443", "0.0.0.0:443", "100.100.1.1:443"} {
		if err := refuseLocalAddress(addr); err == nil {
			t.Errorf("%s: want refused", addr)
		}
	}
	if err := refuseLocalAddress("93.184.216.34:443"); err != nil {
		t.Errorf("public address refused: %v", err)
	}
}

func TestCreateWorldHappyPath(t *testing.T) {
	h, spy, root := newWorldSetup(t, map[string][]string{
		"gamerule keepInventory true": {"Game rule keepInventory is now set to: true"},
		"seed":                        {"Seed: [4242]"},
	})
	spec := NewWorldSpec{
		Name: "Skyblock", LevelType: "minecraft:flat", GeneratorSettings: `{"layers":[]}`,
		Difficulty: "peaceful", GameRules: map[string]string{"keepInventory": "true"},
	}
	text, err := h.CreateWorld(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if text != "created world Skyblock (seed 4242)" {
		t.Errorf("text = %q", text)
	}

	// A blank seed is written as an empty value while the server starts.
	during := parseProps(spy.atStart)
	if v, ok := during["level-seed"]; !ok || v != "" {
		t.Errorf("level-seed at start = %q, %v; want blank", v, ok)
	}
	if during["level-type"] != "minecraft:flat" || during["generate-structures"] != "true" || during["difficulty"] != "peaceful" {
		t.Errorf("settings at start: %v", during)
	}

	// Afterwards the generation settings are back, and difficulty stays as chosen.
	after := parseProps(readFile(t, propertiesFile(h)))
	want := map[string]string{
		"level-seed": "old", "level-type": "minecraft:amplified", "generator-settings": `{"x":1}`,
		"generate-structures": "false", "hardcore": "false", "difficulty": "peaceful", "gamemode": "survival",
	}
	for k, v := range want {
		if after[k] != v {
			t.Errorf("after: %s = %q, want %q", k, after[k], v)
		}
	}

	s, _ := LoadState(h.stateFile())
	if s.World != "Skyblock" {
		t.Errorf("state world = %q, want Skyblock", s.World)
	}
	if compose := readFile(t, filepath.Join(root, "compose.yaml")); !strings.Contains(compose, `LEVEL: "Skyblock"`) {
		t.Errorf("compose not updated:\n%s", compose)
	}
	if !exists(filepath.Join(root, "worlds", "xgcqe8qo", "world", "level.dat")) {
		t.Error("old world was not saved")
	}
	if exists(filepath.Join(root, "data", "world")) {
		t.Error("old world still in data")
	}
}

func TestNewWorldPropertiesDifficulty(t *testing.T) {
	cases := map[string]struct {
		spec    NewWorldSpec
		want    string
		written bool
	}{
		"hardcore overrides easy":   {NewWorldSpec{Hardcore: true, Difficulty: "easy"}, "hard", true},
		"hardcore with blank":       {NewWorldSpec{Hardcore: true}, "hard", true},
		"hardcore false keeps easy": {NewWorldSpec{Hardcore: false, Difficulty: "easy"}, "easy", true},
		"blank leaves it alone":     {NewWorldSpec{}, "", false},
	}
	for what, c := range cases {
		set, _ := newWorldProperties(c.spec)
		got, ok := set["difficulty"]
		if ok != c.written || got != c.want {
			t.Errorf("%s: difficulty = %q, written %v; want %q, written %v", what, got, ok, c.want, c.written)
		}
	}

	// Validate accepts hardcore with another difficulty and leaves the spec's difficulty alone.
	spec := NewWorldSpec{Name: "Hard", Hardcore: true, Difficulty: "easy"}
	if err := spec.Validate(); err != nil {
		t.Errorf("hardcore with easy: %v", err)
	}
	if spec.Difficulty != "easy" {
		t.Errorf("Validate changed difficulty to %q", spec.Difficulty)
	}
}

func TestCreateWorldDownloadsDatapacks(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a/Fancy.zip" || r.URL.Path == "/b/Fancy.zip" {
			w.Write([]byte("zip-" + r.URL.Path))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	swapDatapackClient(t, srv)

	h, _, root := newWorldSetup(t, nil)
	spec := NewWorldSpec{Name: "Skyblock", Datapacks: []string{srv.URL + "/a/Fancy.zip", srv.URL + "/b/Fancy.zip"}}
	if _, err := h.CreateWorld(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	dp := filepath.Join(root, "data", "Skyblock", "datapacks")
	if got := readFile(t, filepath.Join(dp, "Fancy.zip")); got != "zip-/a/Fancy.zip" {
		t.Errorf("first datapack = %q", got)
	}
	if got := readFile(t, filepath.Join(dp, "2-Fancy.zip")); got != "zip-/b/Fancy.zip" {
		t.Errorf("second datapack = %q", got)
	}
}

func TestDatapackDownloadRefusesLocalServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("zip"))
	}))
	t.Cleanup(srv.Close)

	h, spy, root := newWorldSetup(t, nil)
	_, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", Datapacks: []string{srv.URL + "/x.zip"}})
	if err == nil || !strings.Contains(err.Error(), "local or private") {
		t.Fatalf("err = %v, want a refused local address", err)
	}
	for _, c := range spy.calls {
		if strings.HasSuffix(c, " stop") {
			t.Errorf("server stopped for a refused download: %v", spy.calls)
		}
	}
	if !exists(filepath.Join(root, "data", "world", "level.dat")) {
		t.Error("running world was touched")
	}
}

func TestDatapackFailureStopsNothing(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	swapDatapackClient(t, srv)

	h, spy, root := newWorldSetup(t, nil)
	_, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", Datapacks: []string{srv.URL + "/missing.zip"}})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want a 404 error", err)
	}
	for _, c := range spy.calls {
		if strings.HasSuffix(c, " stop") || strings.HasSuffix(c, " up -d") {
			t.Errorf("server was changed by a failed download: %v", spy.calls)
		}
	}
	if s, _ := LoadState(h.stateFile()); s.World != "" {
		t.Errorf("state world = %q, want unchanged", s.World)
	}
	if !exists(filepath.Join(root, "data", "world", "level.dat")) || exists(filepath.Join(root, "data", "Skyblock")) {
		t.Error("worlds changed by a failed download")
	}
}

func TestGameRuleFallsBackToSnakeCase(t *testing.T) {
	h, _, _ := newWorldSetup(t, map[string][]string{
		"gamerule keepInventory true":  {"Unknown or incomplete command, see below for error"},
		"gamerule keep_inventory true": {"Game rule keep_inventory is now set to: true"},
	})
	if _, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", GameRules: map[string]string{"keepInventory": "true"}}); err != nil {
		t.Fatalf("snake_case fallback: %v", err)
	}
}

func TestGameRuleFailureKeepsTheWorld(t *testing.T) {
	h, _, _ := newWorldSetup(t, map[string][]string{
		"gamerule keepInventory true":  {"Unknown or incomplete command"},
		"gamerule keep_inventory true": {"Unknown or incomplete command"},
	})
	text, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", GameRules: map[string]string{"keepInventory": "true"}})
	if err == nil || !strings.Contains(err.Error(), "keepInventory") {
		t.Fatalf("err = %v, want the rule named", err)
	}
	if text != "created world Skyblock" {
		t.Errorf("text = %q", text)
	}
	if s, _ := LoadState(h.stateFile()); s.World != "Skyblock" {
		t.Errorf("state world = %q; the world should still be the new one", s.World)
	}
}

func TestCreateWorldRestoresSettingsWhenServerIsUnhealthy(t *testing.T) {
	h, spy, _ := newWorldSetup(t, nil)
	spy.health = []string{"exited"}
	_, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", Seed: "99"})
	if err == nil || !strings.Contains(err.Error(), "not healthy") {
		t.Fatalf("err = %v", err)
	}
	if got := parseProps(readFile(t, propertiesFile(h)))["level-seed"]; got != "old" {
		t.Errorf("level-seed = %q after failed start, want old", got)
	}
}

func TestCheckNewWorldConflicts(t *testing.T) {
	h, _, root := newWorldSetup(t, nil)
	if err := h.CheckNewWorld(NewWorldSpec{Name: "world"}); err != ErrWorldActive {
		t.Errorf("active name: %v", err)
	}
	writeFile(t, filepath.Join(root, "worlds", "xgcqe8qo", "Taken", "level.dat"), "x")
	if err := h.CheckNewWorld(NewWorldSpec{Name: "Taken"}); err != ErrWorldExists {
		t.Errorf("saved name: %v", err)
	}
	writeFile(t, filepath.Join(root, "data", "Live", "level.dat"), "x")
	if err := h.CheckNewWorld(NewWorldSpec{Name: "Live"}); err != ErrWorldExists {
		t.Errorf("live name: %v", err)
	}
	if err := h.CheckNewWorld(NewWorldSpec{Name: "Fresh"}); err != nil {
		t.Errorf("fresh name: %v", err)
	}
	if err := h.CheckNewWorld(NewWorldSpec{Name: "Fresh", Datapacks: []string{"http://x/a.zip"}}); err == nil {
		t.Error("bad datapack link passed the check")
	}
}

func TestNewWorldEndpoints(t *testing.T) {
	h, _, root := newWorldSetup(t, nil)
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)

	opts := call(t, srv, http.MethodGet, "/api/worlds/new-options", "", nil)
	if opts.StatusCode != http.StatusOK {
		t.Fatalf("new-options without token: %d, want 200", opts.StatusCode)
	}
	var body map[string]any
	json.NewDecoder(opts.Body).Decode(&body)
	rules, _ := json.Marshal(body["game_rules"])
	if !strings.Contains(string(rules), `"key":"keepInventory"`) {
		t.Errorf("game rules missing keepInventory: %s", rules)
	}

	if resp := call(t, srv, http.MethodPost, "/api/worlds", "", map[string]any{"name": "Skyblock"}); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPost, "/api/worlds", agentToken, map[string]any{"name": "../bad"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad name: %d, want 400", resp.StatusCode)
	}
	writeFile(t, filepath.Join(root, "worlds", "xgcqe8qo", "Taken", "level.dat"), "x")
	if resp := call(t, srv, http.MethodPost, "/api/worlds", agentToken, map[string]any{"name": "Taken"}); resp.StatusCode != http.StatusConflict {
		t.Errorf("name taken: %d, want 409", resp.StatusCode)
	}
	if resp := call(t, srv, http.MethodPost, "/api/worlds", agentToken, map[string]any{"name": "Skyblock"}); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("create: %d, want 202", resp.StatusCode)
	}
	a.Wait()
	if s, _ := LoadState(h.stateFile()); s.World != "Skyblock" {
		t.Errorf("state world = %q after create", s.World)
	}
}

func TestNewWorldNeedsRecordedSettings(t *testing.T) {
	h, _, _ := newWorldSetup(t, nil)
	if err := SaveState(h.stateFile(), State{PackID: "xgcqe8qo"}); err != nil {
		t.Fatal(err)
	}
	a := &Agent{Host: h, HostID: "mbp2015", Name: "x", URL: "http://x", Token: agentToken}
	srv := newTestServer(t, a)
	if resp := call(t, srv, http.MethodPost, "/api/worlds", agentToken, map[string]any{"name": "Skyblock"}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("no settings: %d, want 422", resp.StatusCode)
	}
}

// rconLog collects the RCON commands a fake server receives, in order.
type rconLog struct {
	mu   sync.Mutex
	cmds []string
}

func (l *rconLog) add(c string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cmds = append(l.cmds, c)
}

func (l *rconLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.cmds...)
}

// chestCommands keeps the commands that place or load the bonus chest.
func chestCommands(cmds []string) []string {
	var out []string
	for _, c := range cmds {
		if strings.HasPrefix(c, "save-all") || strings.HasPrefix(c, "forceload") || strings.HasPrefix(c, "execute") {
			out = append(out, c)
		}
	}
	return out
}

// bonusSetblock is the command that places the chest at x, z.
func bonusSetblock(x, z int) string {
	return fmt.Sprintf(`execute in minecraft:overworld positioned %d 0 %d positioned over world_surface run setblock ~ ~ ~ minecraft:chest{LootTable:"minecraft:chests/spawn_bonus_chest"}`, x, z)
}

// spawnLevelDat makes the world's level.dat appear when the server starts, with the spawn at x, z.
func spawnLevelDat(t *testing.T, spy *startSpy, root, world string, x, z int) {
	spy.onStart = func() {
		writeLevelDat(t, filepath.Join(root, "data", world, "level.dat"), nbtLegacySpawn(int32(x), 64, int32(z)))
	}
}

func TestCreateWorldBonusChest(t *testing.T) {
	var log rconLog
	h, spy, root := newWorldSetupRecording(t, map[string][]string{"seed": {"Seed: [4242]"}}, log.add)
	spawnLevelDat(t, spy, root, "Skyblock", 8, -24)

	text, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", BonusChest: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "created world Skyblock (seed 4242), bonus chest at 8 -24"; text != want {
		t.Errorf("text = %q, want %q", text, want)
	}
	want := []string{"save-all flush", "forceload add 8 -24", bonusSetblock(8, -24), "forceload remove 8 -24"}
	if got := chestCommands(log.list()); !slices.Equal(got, want) {
		t.Errorf("chest commands:\n got %q\nwant %q", got, want)
	}
}

func TestBonusChestFailureKeepsWorld(t *testing.T) {
	var log rconLog
	h, spy, root := newWorldSetupRecording(t, map[string][]string{
		bonusSetblock(8, -24): {"Unknown or incomplete command, see below for error"},
	}, log.add)
	spawnLevelDat(t, spy, root, "Skyblock", 8, -24)

	text, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", BonusChest: true})
	if err == nil || !strings.Contains(err.Error(), "the bonus chest could not be placed") {
		t.Fatalf("err = %v, want the bonus chest error", err)
	}
	if strings.Contains(text, "bonus chest at") || !strings.HasPrefix(text, "created world Skyblock") {
		t.Errorf("text = %q", text)
	}
	if s, _ := LoadState(h.stateFile()); s.World != "Skyblock" {
		t.Errorf("state world = %q, want Skyblock", s.World)
	}
	got := chestCommands(log.list())
	setblocks := 0
	for _, c := range got {
		if c == bonusSetblock(8, -24) {
			setblocks++
		}
	}
	if setblocks != 1+bonusChestRetries {
		t.Errorf("setblock tried %d times, want %d", setblocks, 1+bonusChestRetries)
	}
	if last := got[len(got)-1]; last != "forceload remove 8 -24" {
		t.Errorf("last chest command = %q, want the chunk released", last)
	}
}

func TestBonusChestWithoutLevelDat(t *testing.T) {
	var log rconLog
	h, _, _ := newWorldSetupRecording(t, nil, log.add)
	text, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock", BonusChest: true})
	if err == nil || !strings.Contains(err.Error(), "the bonus chest could not be placed") {
		t.Fatalf("err = %v, want the bonus chest error", err)
	}
	if text != "created world Skyblock" {
		t.Errorf("text = %q", text)
	}
	for _, c := range chestCommands(log.list()) {
		if !strings.HasPrefix(c, "save-all") {
			t.Errorf("command %q sent without a spawn to place the chest at", c)
		}
	}
}

func TestBonusChestOffSendsNothing(t *testing.T) {
	var log rconLog
	h, _, _ := newWorldSetupRecording(t, nil, log.add)
	text, err := h.CreateWorld(context.Background(), NewWorldSpec{Name: "Skyblock"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "bonus") {
		t.Errorf("text = %q", text)
	}
	if got := chestCommands(log.list()); len(got) != 0 {
		t.Errorf("chest commands with the option off: %q", got)
	}
}
