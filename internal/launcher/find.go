package launcher

import (
	"fmt"
	"strings"
)

// Find resolves "<launcher>/<name>" against the instances of ls.
func Find(ls []Launcher, ref string) (Instance, error) {
	ln, name, ok := strings.Cut(ref, "/")
	if !ok || name == "" {
		return Instance{}, fmt.Errorf("instance %q must look like <launcher>/<name>", ref)
	}
	for _, l := range ls {
		if l.Name() != ln {
			continue
		}
		insts, err := l.Instances()
		if err != nil {
			return Instance{}, err
		}
		for _, inst := range insts {
			if inst.Name == name {
				return inst, nil
			}
		}
	}
	return Instance{}, fmt.Errorf("no %s instance named %q", ln, name)
}
