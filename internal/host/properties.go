package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// PropertySpec describes one setting the Server panel may change.
type PropertySpec struct {
	Key     string   `json:"key"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind"` // "choice", "int", "bool", "text"
	Choices []string `json:"choices,omitempty"`
	Min     int      `json:"min,omitempty"`
	Max     int      `json:"max,omitempty"`
}

// EditableProperties is the allow-list. Anything else in server.properties is left alone,
// and the host refuses to write it. online-mode is left out on purpose: the container sets it.
var EditableProperties = []PropertySpec{
	{Key: "motd", Label: "Message of the day", Kind: "text"},
	{Key: "difficulty", Label: "Difficulty", Kind: "choice", Choices: []string{"peaceful", "easy", "normal", "hard"}},
	{Key: "gamemode", Label: "Default game mode", Kind: "choice", Choices: []string{"survival", "creative", "adventure", "spectator"}},
	{Key: "max-players", Label: "Max players", Kind: "int", Min: 1, Max: 100},
	{Key: "view-distance", Label: "View distance (chunks)", Kind: "int", Min: 3, Max: 32},
	{Key: "simulation-distance", Label: "Simulation distance (chunks)", Kind: "int", Min: 3, Max: 32},
	{Key: "spawn-protection", Label: "Spawn protection (blocks)", Kind: "int", Min: 0, Max: 100},
	{Key: "pvp", Label: "PvP", Kind: "bool"},
	{Key: "allow-flight", Label: "Allow flight", Kind: "bool"},
	{Key: "allow-nether", Label: "Allow the Nether", Kind: "bool"},
	{Key: "spawn-monsters", Label: "Spawn monsters", Kind: "bool"},
	{Key: "white-list", Label: "Whitelist only", Kind: "bool"},
}

var motdRE = regexp.MustCompile(`^[^\r\n]{0,100}$`)

func propertiesFile(h *Host) string { return filepath.Join(h.dataDir(), "server.properties") }

// ReadProperties returns the current value of each editable setting.
func (h *Host) ReadProperties() (map[string]string, error) {
	b, err := os.ReadFile(propertiesFile(h))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("server.properties does not exist yet; start the server once")
	}
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := splitProperty(line); ok {
			values[k] = v
		}
	}
	return values, nil
}

// SetProperties writes the given editable settings and leaves every other line as it was.
// The new values take effect when the server next starts.
func (h *Host) SetProperties(changes map[string]string) error {
	specs := map[string]PropertySpec{}
	for _, p := range EditableProperties {
		specs[p.Key] = p
	}
	for k, v := range changes {
		spec, ok := specs[k]
		if !ok {
			return fmt.Errorf("%s cannot be changed here", k)
		}
		if err := checkValue(spec, v); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(propertiesFile(h))
	if err != nil {
		return errors.New("server.properties does not exist yet; start the server once")
	}
	lines := strings.Split(string(b), "\n")
	seen := map[string]bool{}
	for i, line := range lines {
		k, _, ok := splitProperty(line)
		if !ok {
			continue
		}
		if v, change := changes[k]; change {
			lines[i] = k + "=" + v
			seen[k] = true
		}
	}
	for k, v := range changes {
		if !seen[k] {
			lines = append(lines, k+"="+v)
		}
	}
	out := strings.Join(lines, "\n")
	return writeFileAtomicHost(propertiesFile(h), []byte(out))
}

func checkValue(spec PropertySpec, v string) error {
	switch spec.Kind {
	case "choice":
		for _, c := range spec.Choices {
			if v == c {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of %s", spec.Key, strings.Join(spec.Choices, ", "))
	case "bool":
		if v != "true" && v != "false" {
			return fmt.Errorf("%s must be true or false", spec.Key)
		}
	case "int":
		n, err := strconv.Atoi(v)
		if err != nil || n < spec.Min || n > spec.Max {
			return fmt.Errorf("%s must be a number from %d to %d", spec.Key, spec.Min, spec.Max)
		}
	case "text":
		if !motdRE.MatchString(v) {
			return errors.New("the message must be one line of up to 100 characters")
		}
	}
	return nil
}

// splitProperty reads "key=value" from a line. Comments and blank lines are not properties.
func splitProperty(line string) (key, value string, ok bool) {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "!") {
		return "", "", false
	}
	k, v, found := strings.Cut(t, "=")
	if !found {
		return "", "", false
	}
	return strings.TrimSpace(k), strings.TrimSpace(v), true
}

func writeFileAtomicHost(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".props-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
