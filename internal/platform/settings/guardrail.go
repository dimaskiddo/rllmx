package settings

import (
	"errors"
	"net/netip"
	"regexp"
	"strings"
)

// Guardrail is the checked GUARDRAIL_* configuration: the only places a request
// may go with its secrets and personal data unchecked. Everything else is
// checked, even a provider on this machine.
type Guardrail struct {
	Notices

	// Providers are provider ids, lower-cased.
	Providers []string
	// Models are "provider/model" or a bare model name, lower-cased.
	Models []string
	// Hosts are upstream host names, lower-cased and matched literally.
	Hosts []string
	// Nets are the address ranges an upstream host may sit in.
	Nets []netip.Prefix
}

var (
	idToken  = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/@+-]{0,127}$`)
	hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)*$`)
)

const maxGuardrailEntries = 256

// LoadGuardrail reads the GUARDRAIL_* settings. An entry it cannot read stops
// the start, because skipping it would silently widen or narrow what is checked.
func LoadGuardrail(env Env) (*Guardrail, error) {
	g := &Guardrail{}
	var err error
	if g.Providers, err = idList("GUARDRAIL_ALLOW_PROVIDERS", text(env, "GUARDRAIL_ALLOW_PROVIDERS")); err != nil {
		return nil, err
	}
	if g.Models, err = idList("GUARDRAIL_ALLOW_MODELS", text(env, "GUARDRAIL_ALLOW_MODELS")); err != nil {
		return nil, err
	}
	if err = g.hosts(text(env, "GUARDRAIL_ALLOW_HOSTS")); err != nil {
		return nil, err
	}
	return g, nil
}

func idList(name, raw string) ([]string, error) {
	var out []string
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if !idToken.MatchString(item) {
			return nil, errors.New("settings: " + name + ": an entry is not a valid name")
		}
		if out = append(out, item); len(out) > maxGuardrailEntries {
			return nil, errors.New("settings: " + name + ": too many entries")
		}
	}
	return out, nil
}

func (g *Guardrail) hosts(raw string) error {
	const name = "GUARDRAIL_ALLOW_HOSTS"
	for item := range strings.SplitSeq(raw, ",") {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if len(g.Hosts)+len(g.Nets) >= maxGuardrailEntries {
			return errors.New("settings: " + name + ": too many entries")
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			g.Nets = append(g.Nets, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(item); err == nil {
			g.Nets = append(g.Nets, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		if len(item) > 253 || !hostName.MatchString(item) {
			return errors.New("settings: " + name + ": an entry is not a host name, address or CIDR range")
		}
		g.Hosts = append(g.Hosts, item)
	}
	return nil
}
