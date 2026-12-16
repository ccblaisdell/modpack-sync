package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Limits for a new world's settings and datapacks.
const (
	maxSeedChars        = 64
	maxGeneratorChars   = 4000
	maxLevelTypeChars   = 64
	maxMaxWorldSize     = 29999984
	maxDatapacks        = 10
	maxDatapackURLChars = 500
	maxDatapackBytes    = 100 << 20
	datapackTimeout     = 30 * time.Second
	gameRuleAttempts    = 10 // RCON tries for the first game rule; RCON can lag behind a healthy server
)

// rconRetryWait is the pause between RCON tries. Tests set it to zero.
var rconRetryWait = 3 * time.Second

// datapackClient downloads datapacks. The dialer refuses local and private
// addresses, so a link cannot reach the machine's own services. Tests swap in a
// client for a test server; nothing else changes the check.
var datapackClient = &http.Client{
	Transport: &http.Transport{
		// Proxy stays nil. A proxy would make the connection to the link's host, and
		// the address check would then see the proxy instead.
		DialContext: (&net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error { return refuseLocalAddress(address) },
		}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		if req.URL.Scheme != "https" {
			return errors.New("a redirect went to a non-https address")
		}
		return nil
	},
}

// generationKeys are the server.properties keys that shape world generation. A new
// world sets them, and they are put back afterwards so the next world does not inherit them.
var generationKeys = []string{"level-seed", "level-type", "generator-settings", "generate-structures", "hardcore", "max-world-size"}

var (
	levelTypeRE     = regexp.MustCompile(`^([a-z0-9_.-]+:)?[a-z0-9_./-]+$`)
	unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)
	seedRE          = regexp.MustCompile(`Seed: \[?(-?\d+)\]?`)
	gameRuleMissing = []string{"Unknown or incomplete command", "Incorrect argument", "<--[HERE]", "Unknown game rule"}
)

// NewWorldSpec is the form the New world panel sends.
type NewWorldSpec struct {
	Name               string            `json:"name"`
	Seed               string            `json:"seed"`
	LevelType          string            `json:"level_type"`
	GeneratorSettings  string            `json:"generator_settings"`
	GenerateStructures *bool             `json:"generate_structures"`
	Hardcore           bool              `json:"hardcore"`
	Difficulty         string            `json:"difficulty"`
	Gamemode           string            `json:"gamemode"`
	MaxWorldSize       int               `json:"max_world_size"`
	GameRules          map[string]string `json:"game_rules"`
	Datapacks          []string          `json:"datapacks"`
	BonusChest         bool              `json:"bonus_chest"`
}

// GameRuleSpec is a game rule the New world form can set. Key is the camelCase
// name the API uses; Snake is the name Minecraft 1.21.11 and later use.
type GameRuleSpec struct {
	Key     string `json:"key"`
	Snake   string `json:"-"`
	Label   string `json:"label"`
	Kind    string `json:"kind"` // "bool" or "int"
	Min     int    `json:"min"`
	Max     int    `json:"max"`
	Default string `json:"default"`
}

// GameRules is the table of rules the New world form offers.
var GameRules = []GameRuleSpec{
	{Key: "keepInventory", Snake: "keep_inventory", Label: "Keep inventory on death", Kind: "bool", Default: "false"},
	{Key: "doDaylightCycle", Snake: "advance_time", Label: "Day and night cycle", Kind: "bool", Default: "true"},
	{Key: "doWeatherCycle", Snake: "advance_weather", Label: "Weather changes", Kind: "bool", Default: "true"},
	{Key: "doMobSpawning", Snake: "spawn_mobs", Label: "Mobs spawn naturally", Kind: "bool", Default: "true"},
	{Key: "mobGriefing", Snake: "mob_griefing", Label: "Mobs can break blocks (creepers, endermen)", Kind: "bool", Default: "true"},
	{Key: "naturalRegeneration", Snake: "natural_health_regeneration", Label: "Natural health regeneration", Kind: "bool", Default: "true"},
	{Key: "doInsomnia", Snake: "spawn_phantoms", Label: "Phantoms spawn", Kind: "bool", Default: "true"},
	{Key: "doImmediateRespawn", Snake: "immediate_respawn", Label: "Respawn immediately", Kind: "bool", Default: "false"},
	{Key: "showDeathMessages", Snake: "show_death_messages", Label: "Show death messages", Kind: "bool", Default: "true"},
	{Key: "fallDamage", Snake: "fall_damage", Label: "Fall damage", Kind: "bool", Default: "true"},
	{Key: "drowningDamage", Snake: "drowning_damage", Label: "Drowning damage", Kind: "bool", Default: "true"},
	{Key: "fireDamage", Snake: "fire_damage", Label: "Fire damage", Kind: "bool", Default: "true"},
	{Key: "freezeDamage", Snake: "freeze_damage", Label: "Freezing damage", Kind: "bool", Default: "true"},
	{Key: "doTraderSpawning", Snake: "spawn_wandering_traders", Label: "Wandering traders spawn", Kind: "bool", Default: "true"},
	{Key: "doPatrolSpawning", Snake: "spawn_patrols", Label: "Pillager patrols spawn", Kind: "bool", Default: "true"},
	{Key: "doWardenSpawning", Snake: "spawn_wardens", Label: "Wardens spawn", Kind: "bool", Default: "true"},
	{Key: "announceAdvancements", Snake: "show_advancement_messages", Label: "Announce advancements", Kind: "bool", Default: "true"},
	{Key: "commandBlockOutput", Snake: "command_block_output", Label: "Command blocks show output", Kind: "bool", Default: "true"},
	{Key: "doLimitedCrafting", Snake: "limited_crafting", Label: "Only craft unlocked recipes", Kind: "bool", Default: "false"},
	{Key: "forgiveDeadPlayers", Snake: "forgive_dead_players", Label: "Angered mobs calm down when the player dies", Kind: "bool", Default: "true"},
	{Key: "universalAnger", Snake: "universal_anger", Label: "Angered mobs attack any player", Kind: "bool", Default: "false"},
	{Key: "reducedDebugInfo", Snake: "reduced_debug_info", Label: "Reduced debug screen info", Kind: "bool", Default: "false"},
	{Key: "playersSleepingPercentage", Snake: "players_sleeping_percentage", Label: "Players that must sleep to skip the night (%)", Kind: "int", Min: 0, Max: 100, Default: "100"},
	{Key: "randomTickSpeed", Snake: "random_tick_speed", Label: "Random tick speed (crop growth)", Kind: "int", Min: 0, Max: 4096, Default: "3"},
	{Key: "spawnRadius", Snake: "respawn_radius", Label: "Spawn radius (blocks)", Kind: "int", Min: 0, Max: 128, Default: "10"},
}

// LevelTypeSpec is a world type the New world form offers.
type LevelTypeSpec struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// LevelTypes is the list of world types the form offers.
var LevelTypes = []LevelTypeSpec{
	{ID: "minecraft:normal", Label: "Default"},
	{ID: "minecraft:flat", Label: "Superflat"},
	{ID: "minecraft:large_biomes", Label: "Large biomes"},
	{ID: "minecraft:amplified", Label: "Amplified"},
	{ID: "minecraft:single_biome_surface", Label: "Single biome"},
}

func gameRuleByKey(key string) (GameRuleSpec, bool) {
	for _, r := range GameRules {
		if r.Key == key {
			return r, true
		}
	}
	return GameRuleSpec{}, false
}

// choiceOf returns the allowed values of an editable server setting.
func choiceOf(key string) []string {
	for _, p := range EditableProperties {
		if p.Key == key {
			return p.Choices
		}
	}
	return nil
}

// Validate checks the spec and fills in the default level type. Errors are safe to show the user.
func (s *NewWorldSpec) Validate() error {
	if err := ValidWorldName(s.Name); err != nil {
		return err
	}
	if len(s.Seed) > maxSeedChars || strings.ContainsAny(s.Seed, "\r\n") {
		return fmt.Errorf("the seed must be one line of up to %d characters", maxSeedChars)
	}
	if s.LevelType == "" {
		s.LevelType = "minecraft:normal"
	}
	if len(s.LevelType) > maxLevelTypeChars || !levelTypeRE.MatchString(s.LevelType) {
		return errors.New("the world type must look like minecraft:normal")
	}
	if len(s.GeneratorSettings) > maxGeneratorChars || strings.ContainsAny(s.GeneratorSettings, "\r\n") {
		return fmt.Errorf("the generator settings must be one line of up to %d characters", maxGeneratorChars)
	}
	if s.Difficulty != "" && !slices.Contains(choiceOf("difficulty"), s.Difficulty) {
		return fmt.Errorf("difficulty must be one of %s, or blank", strings.Join(choiceOf("difficulty"), ", "))
	}
	if s.Gamemode != "" && !slices.Contains(choiceOf("gamemode"), s.Gamemode) {
		return fmt.Errorf("game mode must be one of %s, or blank", strings.Join(choiceOf("gamemode"), ", "))
	}
	if s.MaxWorldSize < 0 || s.MaxWorldSize > maxMaxWorldSize {
		return fmt.Errorf("the max world size must be 0 (unchanged) or from 1 to %d", maxMaxWorldSize)
	}
	for _, key := range slices.Sorted(maps.Keys(s.GameRules)) {
		if err := checkGameRule(key, s.GameRules[key]); err != nil {
			return err
		}
	}
	if len(s.Datapacks) > maxDatapacks {
		return fmt.Errorf("a new world takes at most %d datapacks", maxDatapacks)
	}
	for _, link := range s.Datapacks {
		if err := checkDatapackURL(link); err != nil {
			return err
		}
	}
	return nil
}

func checkGameRule(key, value string) error {
	rule, ok := gameRuleByKey(key)
	if !ok {
		return fmt.Errorf("%q is not a game rule this form can set", key)
	}
	switch rule.Kind {
	case "bool":
		if value != "true" && value != "false" {
			return fmt.Errorf("%s must be true or false", key)
		}
	case "int":
		n, err := strconv.Atoi(value)
		if err != nil || n < rule.Min || n > rule.Max {
			return fmt.Errorf("%s must be a whole number from %d to %d", key, rule.Min, rule.Max)
		}
	}
	return nil
}

// checkDatapackURL accepts an https link to a .zip file with no username or password.
// It does not echo the link, which may carry a token.
func checkDatapackURL(link string) error {
	if len(link) > maxDatapackURLChars {
		return fmt.Errorf("a datapack link can be up to %d characters", maxDatapackURLChars)
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("datapack links must be https:// addresses")
	}
	if u.User != nil {
		return errors.New("datapack links may not contain a username or password")
	}
	if !strings.HasSuffix(strings.ToLower(u.Path), ".zip") {
		return errors.New("datapack links must point to a .zip file")
	}
	return nil
}

// NewWorldOptions returns what the New world form offers, with the pack's current
// difficulty and game mode. A missing server.properties gives blank values.
func (h *Host) NewWorldOptions() map[string]any {
	props, _ := h.ReadProperties()
	return map[string]any{
		"level_types":   LevelTypes,
		"game_rules":    GameRules,
		"difficulty":    props["difficulty"],
		"gamemode":      props["gamemode"],
		"max_datapacks": maxDatapacks,
	}
}

// CheckNewWorld reports why a new world cannot be made now, before anything moves.
func (h *Host) CheckNewWorld(spec NewWorldSpec) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	s, err := LoadState(h.stateFile())
	if err != nil {
		return err
	}
	return h.checkNewWorld(s, spec.Name)
}

func (h *Host) checkNewWorld(s State, name string) error {
	if s.PackID == "" {
		return ErrNoPack
	}
	if len(s.Env) == 0 {
		return errNoSettings
	}
	if activeLevel(s) == name {
		return ErrWorldActive
	}
	if pathExists(filepath.Join(h.packWorlds(s.PackID), name)) || pathExists(h.liveWorld(name)) {
		return ErrWorldExists
	}
	return nil
}

// CreateWorld saves the running world, starts a new one with the spec's settings, and
// applies its game rules. The datapacks are downloaded first, so a bad link stops
// nothing. The returned text names the world; it is set even when the error comes later.
func (h *Host) CreateWorld(ctx context.Context, spec NewWorldSpec) (string, error) {
	if err := spec.Validate(); err != nil {
		return "", err
	}
	s, err := LoadState(h.stateFile())
	if err != nil {
		return "", err
	}
	if err := h.checkNewWorld(s, spec.Name); err != nil {
		return "", err
	}
	prev, err := h.ReadProperties()
	if err != nil {
		return "", err
	}
	stage, err := h.fetchDatapacks(ctx, spec.Datapacks)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)

	if err := h.stopServer(ctx); err != nil {
		return "", err
	}
	if err := h.retire(s); err != nil {
		return "", fmt.Errorf("save current world: %w", err)
	}
	if err := h.placeNewWorld(spec, stage); err != nil {
		return "", h.abortNewWorld(ctx, s, prev, spec.Name, err)
	}

	// The generation settings must be in server.properties before the server starts.
	next := s
	next.World = spec.Name
	next.UpdatedAt = h.now()
	created := "created world " + spec.Name
	if err := h.commitRunning(ctx, next); err != nil {
		h.restoreGeneration(prev)
		return created, fmt.Errorf("the world was created but the server did not start: %w", err)
	}
	if err := h.waitHealthy(ctx, healthWait); err != nil {
		h.restoreGeneration(prev)
		return created, fmt.Errorf("the world was created but the server is not healthy: %w", err)
	}

	failed := h.applyGameRules(ctx, spec.GameRules)
	var errs []error
	// Put the settings back even if a rule failed, so the next world starts clean.
	if err := h.restoreGeneration(prev); err != nil {
		errs = append(errs, fmt.Errorf("the settings for later worlds could not be restored: %w", err))
	}
	// The chest is placed whether or not a rule failed. A failure does not fail the world.
	var chest string
	if spec.BonusChest {
		x, z, err := h.placeBonusChest(ctx, spec.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("the bonus chest could not be placed: %w", err))
		} else {
			chest = fmt.Sprintf("bonus chest at %d %d", x, z)
		}
	}
	text := created
	if seed, ok := h.worldSeed(ctx); ok {
		text += " (seed " + seed + ")"
	}
	if chest != "" {
		text += ", " + chest
	}
	if len(failed) > 0 {
		errs = append(errs, fmt.Errorf("these game rules were not set: %s", strings.Join(failed, ", ")))
	}
	return text, errors.Join(errs...)
}

// placeNewWorld writes the generation settings and moves the downloaded datapacks
// into the new world's folder. The old world must already be saved.
func (h *Host) placeNewWorld(spec NewWorldSpec, stage string) error {
	set, unset := newWorldProperties(spec)
	if err := h.patchProperties(set, unset); err != nil {
		return err
	}
	live := h.liveWorld(spec.Name)
	if err := os.MkdirAll(live, 0o755); err != nil {
		return err
	}
	dp := filepath.Join(stage, "datapacks")
	if !pathExists(dp) {
		return nil
	}
	return os.Rename(dp, filepath.Join(live, "datapacks"))
}

// abortNewWorld undoes a create that failed after the old world was saved. It removes
// the new folder, loads the old world back, and starts it again.
func (h *Host) abortNewWorld(ctx context.Context, s State, prev map[string]string, name string, cause error) error {
	h.restoreGeneration(prev)
	if err := removeIfExists(h.liveWorld(name)); err != nil {
		return fmt.Errorf("%w; the new folder could not be removed: %v", cause, err)
	}
	old := activeLevel(s)
	saved := filepath.Join(h.packWorlds(s.PackID), old)
	if pathExists(filepath.Join(saved, "level.dat")) {
		if err := replaceTree(saved, h.liveWorld(old)); err != nil {
			return fmt.Errorf("%w; the previous world could not be loaded back: %v", cause, err)
		}
	}
	if err := h.commitRunning(ctx, s); err != nil {
		return fmt.Errorf("%w; the previous world did not restart: %v", cause, err)
	}
	return cause
}

// newWorldProperties returns the server.properties changes for a new world. Hardcore
// always writes difficulty hard. A blank difficulty or game mode, and a zero max world
// size, leave the current value alone.
func newWorldProperties(spec NewWorldSpec) (map[string]string, []string) {
	structures := true
	if spec.GenerateStructures != nil {
		structures = *spec.GenerateStructures
	}
	set := map[string]string{
		"level-seed":          spec.Seed,
		"level-type":          spec.LevelType,
		"generator-settings":  spec.GeneratorSettings,
		"generate-structures": strconv.FormatBool(structures),
		"hardcore":            strconv.FormatBool(spec.Hardcore),
	}
	switch {
	case spec.Hardcore:
		set["difficulty"] = "hard"
	case spec.Difficulty != "":
		set["difficulty"] = spec.Difficulty
	}
	if spec.Gamemode != "" {
		set["gamemode"] = spec.Gamemode
	}
	if spec.MaxWorldSize > 0 {
		set["max-world-size"] = strconv.Itoa(spec.MaxWorldSize)
	}
	return set, nil
}

// restoreGeneration puts the generation settings back to prev. A key that was absent
// before is removed.
func (h *Host) restoreGeneration(prev map[string]string) error {
	set := map[string]string{}
	var unset []string
	for _, k := range generationKeys {
		if v, ok := prev[k]; ok {
			set[k] = v
		} else {
			unset = append(unset, k)
		}
	}
	return h.patchProperties(set, unset)
}

// patchProperties sets some keys and removes others in server.properties. Every other
// line stays as it was, and missing keys are added at the end.
func (h *Host) patchProperties(set map[string]string, unset []string) error {
	b, err := os.ReadFile(propertiesFile(h))
	if err != nil {
		return errors.New("server.properties does not exist yet; start the server once")
	}
	drop := map[string]bool{}
	for _, k := range unset {
		drop[k] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		k, _, ok := splitProperty(line)
		switch {
		case !ok:
			out = append(out, line)
		case drop[k]:
		case hasKey(set, k):
			out = append(out, k+"="+set[k])
			seen[k] = true
		default:
			out = append(out, line)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		if !seen[k] {
			out = append(out, k+"="+set[k])
		}
	}
	return writeFileAtomicHost(propertiesFile(h), []byte(strings.Join(out, "\n")+"\n"))
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// fetchDatapacks downloads the datapacks into a new folder under the incoming folder.
// The returned folder holds a datapacks subfolder when there are any links.
func (h *Host) fetchDatapacks(ctx context.Context, links []string) (string, error) {
	if err := os.MkdirAll(h.incomingDir(), 0o755); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(h.incomingDir(), "newworld-")
	if err != nil {
		return "", err
	}
	if len(links) == 0 {
		return stage, nil
	}
	dir := filepath.Join(stage, "datapacks")
	if err := os.Mkdir(dir, 0o755); err != nil {
		os.RemoveAll(stage)
		return "", err
	}
	used := map[string]bool{}
	for _, link := range links {
		name := datapackFileName(link, used)
		if err := downloadDatapack(ctx, link, filepath.Join(dir, name)); err != nil {
			os.RemoveAll(stage)
			return "", fmt.Errorf("datapack %s: %w", name, err)
		}
	}
	return stage, nil
}

// datapackFileName picks a safe .zip name for a datapack link. A name already used
// in this world gets a number in front.
func datapackFileName(link string, used map[string]bool) string {
	u, _ := url.Parse(link) // checked by checkDatapackURL
	stem := strings.TrimLeft(unsafeFileChars.ReplaceAllString(path.Base(u.Path), "_"), ".")
	if len(stem) >= 4 && strings.EqualFold(stem[len(stem)-4:], ".zip") {
		stem = stem[:len(stem)-4]
	}
	if stem == "" {
		stem = "datapack"
	}
	name := stem + ".zip"
	for n := 2; used[name]; n++ {
		name = fmt.Sprintf("%d-%s.zip", n, stem)
	}
	used[name] = true
	return name
}

// downloadDatapack saves one link to dst. The URL is left out of errors, since it may carry a token.
func downloadDatapack(ctx context.Context, link, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, datapackTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return errors.New("the link is not valid")
	}
	resp, err := datapackClient.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	// Read one byte past the limit, so an oversize file is seen and not kept.
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxDatapackBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxDatapackBytes {
		err = errors.New("the file is larger than 100 MiB")
	}
	if err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// refuseLocalDial is the dialer's Control hook. It sees the resolved address, so a
// name that resolves to a local address is refused too.
func refuseLocalDial(_, address string, _ syscall.RawConn) error {
	return refuseLocalAddress(address)
}

// carrierGradeNAT is 100.64.0.0/10. net.IP.IsPrivate does not cover it, but Tailscale
// addresses live there, so a link must not reach a tailnet peer or this machine's tailnet address.
var _, carrierGradeNAT, _ = net.ParseCIDR("100.64.0.0/10")

// refuseLocalAddress refuses loopback, private, link-local, unspecified and
// carrier-grade NAT (100.64.0.0/10) addresses.
func refuseLocalAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || carrierGradeNAT.Contains(ip) {
		return errors.New("refusing to connect to a local or private address")
	}
	return nil
}

// applyGameRules sets each rule over RCON and returns the keys that could not be set.
// Rules are tried by their camelCase name, then by the snake_case name newer servers use.
func (h *Host) applyGameRules(ctx context.Context, rules map[string]string) []string {
	var failed []string
	for i, key := range slices.Sorted(maps.Keys(rules)) {
		rule, ok := gameRuleByKey(key)
		if !ok {
			failed = append(failed, key)
			continue
		}
		call := h.rconCall
		if i == 0 {
			call = h.rconRetry
		}
		value := rules[key]
		reply, err := call(ctx, "gamerule "+rule.Key+" "+value)
		if err == nil && gameRuleUnknown(reply) {
			reply, err = h.rconCall(ctx, "gamerule "+rule.Snake+" "+value)
		}
		if err != nil || gameRuleUnknown(reply) {
			failed = append(failed, key)
		}
	}
	return failed
}

// rconRetry runs a command, retrying when RCON does not answer yet.
func (h *Host) rconRetry(ctx context.Context, command string) (string, error) {
	for attempt := 1; ; attempt++ {
		reply, err := h.rconCall(ctx, command)
		if err == nil || attempt == gameRuleAttempts {
			return reply, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(rconRetryWait):
		}
	}
}

// gameRuleUnknown reports whether the server's reply says it does not know the rule name.
func gameRuleUnknown(reply string) bool {
	for _, m := range gameRuleMissing {
		if strings.Contains(reply, m) {
			return true
		}
	}
	return false
}

// bonusChestRetries is how many more times the chest command is tried when the
// chunk is not ready yet.
const bonusChestRetries = 5

// bonusChestNotReady lists replies that mean the command ran too early, so it is worth another try.
var bonusChestNotReady = []string{"not loaded", "Unknown or incomplete", "<--[HERE]"}

// placeBonusChest puts the spawn bonus chest that a vanilla world gets at its spawn,
// in the running world. Vanilla servers have no setting for it. It returns the spawn
// position used. The server must be healthy.
func (h *Host) placeBonusChest(ctx context.Context, world string) (int, int, error) {
	// Flushing writes the spawn into level.dat. A failed flush is ignored: the file is read either way.
	h.rconRetry(ctx, "save-all flush")
	x, z, err := readSpawn(filepath.Join(h.liveWorld(world), "level.dat"))
	if err != nil {
		return 0, 0, err
	}
	// forceload keeps the spawn chunk loaded while the chest is placed. It is
	// removed even if the placement failed, so the chunk is not kept loaded.
	if _, err := h.rconCall(ctx, fmt.Sprintf("forceload add %d %d", x, z)); err != nil {
		return x, z, err
	}
	placeErr := h.setBonusChest(ctx, x, z)
	_, removeErr := h.rconCall(ctx, fmt.Sprintf("forceload remove %d %d", x, z))
	if removeErr != nil {
		removeErr = fmt.Errorf("the spawn chunk could not be released: %w", removeErr)
	}
	return x, z, errors.Join(placeErr, removeErr)
}

// setBonusChest runs the setblock command for the chest at x, z. It tries again while the chunk is not ready.
func (h *Host) setBonusChest(ctx context.Context, x, z int) error {
	cmd := fmt.Sprintf(`execute in minecraft:overworld positioned %d 0 %d positioned over world_surface run setblock ~ ~ ~ minecraft:chest{LootTable:"minecraft:chests/spawn_bonus_chest"}`, x, z)
	for retries := 0; ; retries++ {
		reply, err := h.rconCall(ctx, cmd)
		if err != nil {
			return err
		}
		if !bonusChestNotReadyReply(reply) {
			return nil
		}
		if retries == bonusChestRetries {
			return fmt.Errorf("the server said: %s", strings.TrimSpace(reply))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rconRetryWait):
		}
	}
}

func bonusChestNotReadyReply(reply string) bool {
	for _, m := range bonusChestNotReady {
		if strings.Contains(reply, m) {
			return true
		}
	}
	return false
}

// worldSeed asks the running server for its seed. It is best effort.
func (h *Host) worldSeed(ctx context.Context) (string, bool) {
	out, err := h.rconCall(ctx, "seed")
	if err != nil {
		return "", false
	}
	m := seedRE.FindStringSubmatch(out)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
