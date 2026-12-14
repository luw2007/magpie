package provider

// A key's own price rate (@tnt12231 on X): a relay sells keys in groups
// that bill at different rates against the official price, 0.5× on one
// and 1.2× on another, under one endpoint. Each key the user gave a rate
// of its own bills at it wherever a call it sent is counted (the Usage
// page, a key's spend cap and its typed balance); other keys bill at a
// read relay group rate times TopUpRate, else PriceRate. A price the user
// set for a model stands as
// set, as it does under the provider's rate.

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"

	"github.com/yetone/magpie/internal/settings"
)

// keyRateStableRef resolves a key-rate reference to the canonical key ID.
// Persisted rate maps use stable IDs; fingerprints remain accepted for
// historical usage and for unsaved providers.
func (p Provider) keyRateStableRef(ref string) string {
	raw := strings.TrimSpace(ref)
	lower := strings.ToLower(raw)
	if lower == "" {
		return ""
	}
	if id, ok := p.KeyFingerprints[lower]; ok && id != "" {
		lower = strings.ToLower(id)
	}
	for _, k := range p.Keys {
		if k.ID != "" && strings.EqualFold(k.ID, lower) {
			return strings.ToLower(k.ID)
		}
		if k.ID != "" && k.Name != "" && strings.EqualFold(k.Name, raw) {
			return strings.ToLower(k.ID)
		}
		if k.Key != "" && (k.Key == raw || keyID(k.Key) == lower) {
			if k.ID != "" {
				return strings.ToLower(k.ID)
			}
			return keyID(k.Key)
		}
	}
	if p.KeyID != "" && strings.EqualFold(p.KeyID, lower) {
		return strings.ToLower(p.KeyID)
	}
	if p.Key != "" && (p.Key == raw || keyID(p.Key) == lower) {
		return strings.ToLower(p.keyIdentity(p.Key))
	}
	return lower
}

// KeyPriceRate is the price rate the key ref bills at: its own when the
// user gave it one, else its relay's read group rate times TopUpRate,
// else the provider's (0: the price as listed). own says the user set it.
func (p Provider) KeyPriceRate(ref string) (rate float64, own bool) {
	refRaw := strings.TrimSpace(ref)
	raw := strings.ToLower(refRaw)
	if raw == "" {
		if r, ok := p.readKeyPriceRate(refRaw); ok {
			return r, false
		}
		return p.PriceRate, false
	}
	if len(p.KeyPriceRates) > 0 {
		_, blocked := p.KeyFingerprints[raw]
		if id, mapped := p.KeyFingerprints[raw]; mapped && id != "" {
			blocked = false
		}
		if !blocked {
			if r, ok := p.KeyPriceRates[raw]; ok && r > 0 {
				return r, true
			}
		}
		stable := p.keyRateStableRef(refRaw)
		if r, ok := p.KeyPriceRates[stable]; ok && r > 0 {
			return r, true
		}
	}
	if r, ok := p.readKeyPriceRate(refRaw); ok {
		return r, false
	}
	return p.PriceRate, false
}

// readKeyPriceRate is the key's group rate read from its relay times the
// provider's top-up rate and the key's factor, when it has a top-up rate
// and a rate was read.
func (p Provider) readKeyPriceRate(keyID string) (float64, bool) {
	if p.TopUpRate <= 0 || p.Account != nil || keyID == "" {
		return 0, false
	}
	g, ok := p.KeyGroupRate(keyID)
	if !ok {
		return 0, false
	}
	return math.Round(g*p.TopUpRate*p.KeyRateFactor(p.keyRateStableRef(keyID))*1e6) / 1e6, true
}

// KeyRateFactor is what the key keyID's read rate is multiplied by
// (@YIXIE233 on X: under one relay a group whose upstream caches 90% of a
// prompt costs a third of one that caches 60%, at the same group rate): the
// one the user gave it, else 1. It never changes a rate the user typed.
func (p Provider) KeyRateFactor(keyID string) float64 {
	if len(p.KeyRateFactors) == 0 {
		return 1
	}
	refRaw := strings.TrimSpace(keyID)
	raw := strings.ToLower(refRaw)
	if raw == "" {
		return 1
	}
	_, blocked := p.KeyFingerprints[raw]
	if id, mapped := p.KeyFingerprints[raw]; mapped && id != "" {
		blocked = false
	}
	if !blocked {
		if f, ok := p.KeyRateFactors[raw]; ok && KeyRateFactorOK(f) == "" {
			return f
		}
	}
	stable := p.keyRateStableRef(refRaw)
	if f, ok := p.KeyRateFactors[stable]; ok && KeyRateFactorOK(f) == "" {
		return f
	}
	return 1
}

// KeyRateFactorOK says what is wrong with a key's factor, "" when nothing:
// above 0 up to 1000, at most four decimals. None is 1.
func KeyRateFactorOK(f float64) string {
	if math.IsNaN(f) || f <= 0 || f > 1000 {
		return "a key's factor is above 0 up to 1000; take it off for 1"
	}
	if math.Abs(f*10000-math.Round(f*10000)) > 1e-6 {
		return "a key's factor has at most four decimals, like 1.25"
	}
	return ""
}

// SetKeyRateFactor gives the key ref (its id or name) of the provider id
// a factor on its read rate, or with nil none (1) again. Nothing is read
// from the relay for it.
func SetKeyRateFactor(id, ref string, f *float64) error {
	if f != nil {
		if bad := KeyRateFactorOK(*f); bad != "" {
			return fmt.Errorf("%s, not %v", bad, *f)
		}
	}
	p, err := Find(id)
	if err != nil {
		return err
	}
	if p.Account != nil {
		return fmt.Errorf("%s is a subscription: a factor is for an API key's read rate", p.Name)
	}
	r, ok := p.accountRef(ref)
	if !ok {
		return fmt.Errorf("%s has no key %q", p.Name, ref)
	}
	k := strings.ToLower(r)
	m := maps.Clone(p.KeyRateFactors)
	if m == nil {
		m = map[string]float64{}
	}
	if f == nil {
		if _, had := m[k]; !had {
			return nil
		}
		delete(m, k)
	} else {
		m[k] = *f
	}
	p.KeyRateFactors = m
	return Save(*p)
}

// ParseKeyRateFactor reads a key's factor as the CLI takes it: a number
// ("1.5", "1.5x", "×0.8"), or default (nil) for none.
func ParseKeyRateFactor(s string) (*float64, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "default", "off", "none", "-":
		return nil, nil
	}
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(v, "×"), "x"), "x"))
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return nil, fmt.Errorf("a key's factor is a number like 1.5 or 0.8, or default for none, not %q", s)
	}
	if bad := KeyRateFactorOK(f); bad != "" {
		return nil, fmt.Errorf("%s, not %v", bad, f)
	}
	return &f, nil
}

// normalKeyRateFactors is m as it is kept: key ids in lower case, factors
// that aren't one, and 1, left out; nil for none.
func normalKeyRateFactors(m map[string]float64) map[string]float64 {
	var out map[string]float64
	for k, f := range m {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || f == 1 || KeyRateFactorOK(f) != "" {
			continue
		}
		if out == nil {
			out = map[string]float64{}
		}
		out[k] = f
	}
	return out
}

// atKeyRate is p as the key keyID bills: its price rate the key's own when
// it has one, so pricing p prices that key's calls. A read rate of 0 (a
// free group) prices at nothing, not as listed, and a read rate carries
// the group's peak hours read with it (keyPeak); a rate the user gave
// the key has none.
func (p Provider) atKeyRate(keyID string) Provider {
	if keyID == "" {
		return p
	}
	var own bool
	p.PriceRate, own = p.KeyPriceRate(keyID)
	p.zeroRate, p.keyPeak = false, nil
	if !own {
		if _, read := p.readKeyPriceRate(keyID); read {
			p.zeroRate = p.PriceRate == 0
			p.keyPeak = readKeyPeak(p.ID, p.keyRateReadRef(keyID))
		}
	}
	return p
}

// pricedWindows is p's windows for model, with its key's peak hours
// (keyPeak) after them, unless the user set model's price themselves,
// which the key's read rate leaves as set and so its peak too.
func (p Provider) pricedWindows(s settings.Settings, model string) []RateWindow {
	ws := p.RateWindowsForModel(model)
	if p.keyPeak == nil {
		return ws
	}
	if _, set := userPrice(s, p, model); set {
		return ws
	}
	return append(ws, p.keyPeak.window())
}

// KeyPriceRateOK says what is wrong with a key's own price rate, "" when
// nothing: above 0 up to 1000, at most three decimals. None is no value:
// the key bills at the provider's rate.
func KeyPriceRateOK(r float64) string {
	if bad := PriceRateOK(r); bad != "" {
		return bad
	}
	if r == 0 {
		return "a key's own price rate is above 0; take it off for the provider's"
	}
	return ""
}

// SetKeyPriceRate gives the key ref (its id or name) of the provider id a
// price rate of its own, or with nil the provider's again.
func SetKeyPriceRate(id, ref string, rate *float64) error {
	if rate != nil {
		if bad := KeyPriceRateOK(*rate); bad != "" {
			return fmt.Errorf("%s, not %v", bad, *rate)
		}
	}
	p, err := Find(id)
	if err != nil {
		return err
	}
	if p.Account != nil {
		return fmt.Errorf("%s is a subscription: a price rate of its own is for an API key (the provider's is in its editor)", p.Name)
	}
	r, ok := p.accountRef(ref)
	if !ok {
		return fmt.Errorf("%s has no key %q", p.Name, ref)
	}
	k := strings.ToLower(r)
	m := map[string]float64{}
	for id, v := range p.KeyPriceRates {
		m[id] = v
	}
	if rate == nil {
		if _, had := m[k]; !had {
			return nil
		}
		delete(m, k)
	} else {
		m[k] = *rate
	}
	p.KeyPriceRates = m
	return Save(*p)
}

// ParseKeyPriceRate reads a key's price rate as the CLI takes it: a number
// ("0.8", "1.5x", "×1.2"), or default (nil) for the provider's.
func ParseKeyPriceRate(s string) (*float64, error) {
	v := strings.ToLower(strings.TrimSpace(s))
	switch v {
	case "default", "provider", "off", "none", "-":
		return nil, nil
	}
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(v, "×"), "x"), "x"))
	r, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return nil, fmt.Errorf("a key's price rate is a number like 0.8 or 1.5, or default for the provider's, not %q", s)
	}
	if bad := KeyPriceRateOK(r); bad != "" {
		return nil, fmt.Errorf("%s, not %v", bad, r)
	}
	return &r, nil
}

// normalKeyPriceRates is m as it is kept: key ids in lower case, rates
// that aren't one left out; nil for none.
func normalKeyPriceRates(m map[string]float64) map[string]float64 {
	var out map[string]float64
	for k, r := range m {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || KeyPriceRateOK(r) != "" {
			continue
		}
		if out == nil {
			out = map[string]float64{}
		}
		out[k] = r
	}
	return out
}
