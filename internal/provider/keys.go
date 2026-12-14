package provider

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// KeyAccount is a persisted credential with an identity independent of its secret.
type KeyAccount struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Key  string `json:"key"`
	// OffUntil is when a key turned off for a while is used again by
	// itself, RFC 3339 (key_off_until.go); "" for one off until turned on
	// again. A string, as an account's is: one that doesn't read is due.
	OffUntil string `json:"offUntil,omitempty"`
	// Protocol, when set, is the only one the key works with: some relays
	// give out one key for Anthropic and another for OpenAI. Empty is any.
	Protocol Protocol `json:"protocol,omitempty"`
	Off      bool     `json:"off,omitempty"`
	PoolRefs []string `json:"poolRefs,omitempty"`
	Models   []string `json:"models,omitempty"`
	// Weight is the key's share of the requests when the provider's
	// routing is Weighted (#841): one with 3 takes three for every one a
	// key with 1 takes. None, or 0, counts as 1.
	Weight int `json:"weight,omitempty"`
	// Plan, on a preset whose plans are sold on keys of their own
	// (PresetDef.KeyPlans), is the id of the Region the key is for: its
	// requests go to that plan's endpoints, and it is asked only for that
	// plan's models. Empty is the provider's own plan, as before.
	Plan string `json:"plan,omitempty"`
}

type KeyInfo struct {
	ID     string `json:"id"` // stable identity, to name it in a switch
	Name   string `json:"name,omitempty"`
	Masked string `json:"masked"`
	Active bool   `json:"active"` // the first, where requests go
	On     bool   `json:"on"`     // in use: the first, or next in line
	// OffUntil is when a key stopped for a while is used again by itself;
	// nil while it is on, or off until turned on again.
	OffUntil *time.Time `json:"offUntil,omitempty"`

	Protocol Protocol `json:"protocol,omitempty"` // the only one it works with
	PoolRefs []string `json:"poolRefs,omitempty"`
	Models   []string `json:"models,omitempty"`
	Weight   int      `json:"weight,omitempty"` // its share when routing is Weighted
	Plan     string   `json:"plan,omitempty"`   // its plan's region id, "" for the provider's

	// Rest is why the gateway passes it over now, after a failure, and
	// until when; nil while it takes requests.
	Rest *KeyRest `json:"rest,omitempty"`
	// Rests are its models' own rests and notices (key/model), soonest
	// back first: where a refusal rests the model alone (OpenCode Go's
	// paid models with its windows used up), the key still serves the
	// others, so the row says which are out without dimming the key
	// (xzhih on X, #7773).
	Rests []KeyRest `json:"rests,omitempty"`
	// Spend is the spend cap set on it and what it has spent in its
	// period; nil with none.
	Spend *KeySpend `json:"spend,omitempty"`
	// UsageCap: its own usage windows are read, so it can be capped at a
	// share of them; CapHeld is how the cap holds it now (key_allowance.go,
	// account_caps.go), nil while it takes requests
	UsageCap bool         `json:"usageCap,omitempty"`
	CapHeld  *KeyCapState `json:"capHeld,omitempty"`
	// Balance is the balance the user typed for it and what is left of
	// it by magpie's count (key_balance_own.go); nil with none.
	Balance *BalanceEstimate `json:"balance,omitempty"`
	// BalanceAuth is the balance query of its own account, where it isn't
	// the provider's (key_balance_auth.go); nil with none.
	BalanceAuth *KeyBalanceAuthInfo `json:"balanceAuth,omitempty"`
	// AccessKey is the access key of its own account its plan is read
	// with, where it isn't the provider's (key_access_key.go); nil with
	// none.
	AccessKey *KeyAccessKeyInfo `json:"accessKey,omitempty"`
	// Qianfan is the Baidu Cloud console sign-in of its own account its
	// Token Plan is read with, where it isn't the provider's
	// (qianfan_plan.go); nil with none.
	Qianfan *KeySignInInfo `json:"qianfan,omitempty"`
}

// KeySpend is a key's spend cap as its row tells it: the cap, what magpie
// counted spent in its period, when that renews (none for a cap in all),
// and whether routing holds the key at it now.
type KeySpend struct {
	SpendCap
	Spent float64    `json:"spent"`
	Reset *time.Time `json:"reset,omitempty"`
	Held  bool       `json:"held,omitempty"`
}

// KeyCapState is a key held at its usage cap: the share used of the fullest
// window at its cap, that cap and when the last such window renews (zero
// when one doesn't say). Free are the models on its list the cap holds
// none of (KeyCapLeaves): OpenCode Go's free models, which no window
// counts, still go to the key (xzhih on X, #7773).
type KeyCapState struct {
	Used float64   `json:"used"`
	Cap  float64   `json:"cap"`
	Back time.Time `json:"back,omitzero"`
	Free []string  `json:"free,omitempty"`
}

// KeyRest is a key's rest as the gateway keeps it: failQuota, failRate…,
// the status it answered, until when, and the key to lift it by.
type KeyRest struct {
	Why    string    `json:"why"`
	Status int       `json:"status"`
	Until  time.Time `json:"until"`
	Key    string    `json:"key"`
	// Probed: the gateway asks it again in the background, and lifts the
	// rest as soon as it answers (gateway/rest_probe.go)
	Probed bool `json:"probed,omitempty"`
	// By: what set how long (gateway.Rest.By): "resets" or "retry-after"
	// when the vendor named the time, "disabled" for an account its
	// vendor disabled, out until the user acts
	By string `json:"by,omitempty"`
	// Vendor: who disabled it, for a "disabled" rest (gateway.Rest.Vendor)
	Vendor string `json:"vendor,omitempty"`
	// Model: the one model resting, the account still answering its
	// others; "" for the whole account or key
	Model string `json:"model,omitempty"`
	// Error: what the vendor said
	Error string `json:"error,omitempty"`
	// Rate: the vendor called it a rate limit and named when it lifts
	// (gateway.Rest.Rate): the page says rate limited, not quota used up
	Rate bool `json:"rate,omitempty"`
	// Notice: it rests no more, but the vendor's limit is still shown
	// (gateway.LimitNotice): Until is when the vendor said it lifts, zero
	// when it named no time, and At when it was refused
	Notice bool      `json:"notice,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// RestKey is what the gateway rests the key k of a provider by: the
// provider's id while it has one key on, else the id and the key's.
func (p Provider) RestKey(k KeyInfo) string { return p.RestKeys()(k) }

// RestKeys is RestKey for each of a provider's keys in turn, whether it
// has more than one on found once: found again for every key, a list of
// a thousand keys was read a thousand times over, and the Providers page
// took seconds to draw it, minutes for five thousand (@NetRozee on X).
func (p Provider) RestKeys() func(KeyInfo) string {
	several := p.severalOn()
	return func(k KeyInfo) string {
		if several {
			return p.ID + "#" + k.ID
		}
		return p.ID
	}
}

// severalOn is len(p.KeysOn()) > 1 without listing them: a key on after
// the first that isn't the first again.
func (p Provider) severalOn() bool {
	if p.Key == "" {
		return false
	}
	for _, k := range p.Keys {
		if !k.Off && k.Key != "" && k.Key != p.Key {
			return true
		}
	}
	return false
}

func newKeyID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("generating key identity: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// KeyShown is how a key is shown: by the name the user gave it, else
// masked. Every list, card, log and message names a key through it (or
// KeyInfo.Shown, KeyShownOf), so a key reads the same everywhere
// (quentin_hsu on X: a named key still read as its mask in places).
func KeyShown(name, key string) string {
	if name != "" {
		return name
	}
	return Mask(key)
}

// Shown is KeyShown of a listed key: its name, else masked, else its
// stable identity.
func (k KeyInfo) Shown() string {
	if k.Name != "" {
		return k.Name
	}
	if k.Masked != "" {
		return k.Masked
	}
	return k.ID
}

// KeyShownOf is how the key of stable identity or fingerprint kid, one of
// the provider pid's, is shown now: by its name as it is now, so a rename
// reaches what was recorded before it, including a secret since rotated;
// else kept, what the record kept of it (its name or mask then); else kid.
func KeyShownOf(pid, kid, kept string) string {
	if p := lookIn(sharedAll(), pid); p != nil && kid != "" {
		ref := strings.ToLower(kid)
		if id, ok := p.KeyFingerprints[ref]; ok {
			ref = strings.ToLower(id)
		}
		if ref != "" {
			if p.Key != "" && (strings.EqualFold(p.KeyID, ref) || keyID(p.Key) == ref) {
				return KeyShown(p.KeyName, p.Key)
			}
			for _, k := range p.Keys {
				if k.Key != "" && (strings.EqualFold(k.ID, ref) || keyID(k.Key) == ref) {
					return KeyShown(k.Name, k.Key)
				}
			}
		}
	}
	return cmp.Or(kept, kid)
}

// RestParts are the parts of a rest or checkpoint id as the gateway makes
// them (RestKey, ServedID): "pid@user" an account's, "pid#kid" a key's,
// "pid" a provider's with one key, each with "/model" after it for a
// rest of one model. A provider's id holds none of the marks, nor an
// account or key identity a "/", so the first mark ends the id and the
// first "/" the account, whatever the model's id holds.
func RestParts(id string) (pid, user, kid, model string) {
	i := strings.IndexAny(id, "@#/")
	if i < 0 {
		return id, "", "", ""
	}
	pid, mark, rest := id[:i], id[i], id[i+1:]
	if mark == '/' {
		return pid, "", "", rest
	}
	who, model, _ := strings.Cut(rest, "/")
	if mark == '#' {
		return pid, "", who, model
	}
	return pid, who, "", model
}

// RestShown is a rest or checkpoint id (RestParts) as a message shows
// it: the provider's name, and the account or key by how it is shown
// now ("Claude Code (work)", "DeepSeek (team key) · deepseek-v4").
func RestShown(id string) string {
	pid, user, kid, model := RestParts(id)
	name := pid
	if p := lookIn(sharedAll(), pid); p != nil && p.Name != "" {
		name = p.Name
	} else if n, _ := KnownFace(pid); n != "" {
		name = n
	}
	switch {
	case user != "":
		name += " (" + AccountShownOf(pid, user) + ")"
	case kid != "":
		name += " (" + KeyShownOf(pid, kid, "") + ")"
	}
	if model != "" {
		name += " · " + model
	}
	return name
}

// keyID is the legacy secret fingerprint used by persisted per-key maps.
func keyID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:5])
}

// KeyID returns the legacy secret fingerprint. KeyAccount.ID is the stable
// identity used for selection and stays unchanged when its secret rotates.
func KeyID(key string) string { return keyID(key) }

// keyIdentity resolves a credential to its stable identity. An unsaved bare
// provider still uses its legacy fingerprint until normalizeKeys gives it an ID.
func (p Provider) keyIdentity(key string) string {
	if key == "" {
		return ""
	}
	if p.Key == key && p.KeyID != "" {
		for _, k := range p.Keys {
			if k.ID == p.KeyID && k.Key == key {
				return p.KeyID
			}
		}
	}
	for _, k := range p.Keys {
		if k.Key == key && k.ID != "" {
			return k.ID
		}
	}
	return keyID(key)
}

// mergeKey lists the constructor's Key among Keys when none of them holds
// it; Key is never persisted as a mirror.
func (p *Provider) mergeKey() {
	if p.Account != nil {
		return
	}
	if strings.TrimSpace(p.Key) != "" && !slices.ContainsFunc(p.Keys, func(k KeyAccount) bool { return strings.TrimSpace(k.Key) == strings.TrimSpace(p.Key) }) {
		p.Keys = append([]KeyAccount{{Key: strings.TrimSpace(p.Key), Name: p.KeyName, Protocol: p.KeyProtocol, Weight: p.KeyWeight, Plan: p.KeyPlan}}, p.Keys...)
	}
}

// adoptKeyIDs gives each key with no id the id of the stored key holding
// the same secret, so saving a provider built from a bare Key, or from keys
// that lost their ids, keeps the identities that pools, rests and usage
// name them by instead of minting new ones.
func (p *Provider) adoptKeyIDs(was []KeyAccount) {
	if p.Account != nil || len(was) == 0 {
		return
	}
	p.mergeKey()
	taken := make(map[string]bool, len(p.Keys))
	for _, k := range p.Keys {
		if k.ID != "" {
			taken[k.ID] = true
		}
	}
	for i := range p.Keys {
		k := &p.Keys[i]
		if k.ID != "" {
			continue
		}
		for _, w := range was {
			if w.ID != "" && !taken[w.ID] && strings.TrimSpace(w.Key) == strings.TrimSpace(k.Key) {
				k.ID = w.ID
				taken[w.ID] = true
				break
			}
		}
	}
}

// rememberKeyFingerprint keeps the identity of a credential before rotation.
func (p *Provider) rememberKeyFingerprint(key, id string) {
	if p.KeyFingerprints == nil {
		p.KeyFingerprints = make(map[string]string)
	}
	fingerprint := keyID(strings.TrimSpace(key))
	if _, exists := p.KeyFingerprints[fingerprint]; !exists {
		p.KeyFingerprints[fingerprint] = strings.ToLower(id)
	}
}

// stableKeySettings carries legacy fingerprint settings to the matching key's
// persistent identity without changing a map shared with another provider view.
func stableKeySettings[V any](keys []KeyAccount, settings map[string]V) map[string]V {
	if len(settings) == 0 {
		return settings
	}
	var out map[string]V
	for _, k := range keys {
		id := accountKey(k.ID)
		if _, ok := settings[id]; ok || k.Key == "" {
			continue
		}
		legacy := keyID(k.Key)
		if value, ok := settings[legacy]; ok {
			if out == nil {
				out = maps.Clone(settings)
			}
			out[id] = value
			delete(out, legacy)
		}
	}
	if out != nil {
		return out
	}
	return settings
}

func (p *Provider) normalizeKeys() {
	if p.Account != nil {
		return
	} // OAuth credentials never become saved keys
	p.mergeKey()
	seen := make(map[string]bool, len(p.Keys))
	for i := range p.Keys {
		k := &p.Keys[i]
		k.Key, k.Name = strings.TrimSpace(k.Key), strings.TrimSpace(k.Name)
		if k.ID == "" || seen[k.ID] {
			k.ID = newKeyID()
		}
		seen[k.ID] = true
		k.Models = cleanList(k.Models)
	}
	p.Key, p.KeyID, p.KeyName, p.KeyProtocol, p.KeyWeight, p.KeyPlan = "", "", "", "", 0, ""
	for _, k := range p.Keys {
		if !k.Off && k.Key != "" {
			p.Key, p.KeyID = k.Key, k.ID
			p.KeyName, p.KeyProtocol, p.KeyWeight, p.KeyPlan = k.Name, k.Protocol, k.Weight, k.Plan
			break
		}
	}
}

// SelectedKey returns metadata for the runtime credential.
func (p Provider) SelectedKey() KeyAccount {
	if p.KeyID != "" {
		for _, k := range p.Keys {
			if k.ID == p.KeyID {
				return k
			}
		}
	}
	return KeyAccount{ID: p.KeyID, Name: p.KeyName, Key: p.Key, Protocol: p.KeyProtocol, Weight: p.KeyWeight, Plan: p.KeyPlan}
}

// first and setFirst expose the runtime selection to plan-specific views.
func (p *Provider) first() KeyAccount { return p.SelectedKey() }
func (p *Provider) setFirst(k KeyAccount) {
	p.Key, p.KeyID = k.Key, k.ID
	p.KeyName, p.KeyProtocol, p.KeyWeight, p.KeyPlan = k.Name, k.Protocol, k.Weight, k.Plan
}

// KeyList is a provider's keys, in the order requests try them.
func (p Provider) KeyList() []KeyInfo {
	p.Keys = append([]KeyAccount(nil), p.Keys...)
	// A saved provider has stable IDs. A bare constructor is only a view,
	// so keep its legacy fingerprints deterministic rather than minting a
	// different transient ID on every KeyList call.
	p.mergeKey()
	for i := range p.Keys {
		if p.Keys[i].ID == "" {
			p.Keys[i].ID = keyID(p.Keys[i].Key)
		}
	}
	if p.KeyID == "" && p.Key != "" {
		p.KeyID = keyID(p.Key)
	}
	var out []KeyInfo
	for _, k := range p.Keys {
		out = append(out, KeyInfo{
			ID:          k.ID,
			Name:        k.Name,
			Masked:      Mask(k.Key),
			Active:      k.ID == p.KeyID,
			On:          !k.Off,
			Protocol:    k.Protocol,
			PoolRefs:    k.PoolRefs,
			Models:      k.Models,
			Weight:      k.Weight,
			Plan:        k.Plan,
			OffUntil:    keyOffUntil(k),
			AccessKey:   p.keyAccessKeyInfo(k.Key),
			BalanceAuth: p.keyBalanceAuthInfo(k.Key),
			Qianfan:     p.qianfanKeyInfo(k.Key),
		})
	}
	return out
}

// KeysOn is the keys in use, first to last, each secret once.
func (p Provider) KeysOn() []KeyAccount {
	keysListed.Add(1)
	if p.Account != nil {
		return nil
	}
	var out []KeyAccount
	seen := make(map[string]bool, len(p.Keys)+1)
	if p.KeyID == "" && p.Key != "" && !slices.ContainsFunc(p.Keys, func(k KeyAccount) bool { return k.Key == p.Key }) {
		out = append(out, p.first()) // unsaved constructor only
		seen[p.Key] = true
	}
	for _, k := range p.Keys {
		if !k.Off && k.Key != "" && !seen[k.Key] {
			seen[k.Key] = true
			out = append(out, k)
		}
	}
	return out
}

func keyProtocolOK(proto Protocol) error {
	switch proto {
	case "", Chat, Responses, Anthropic, Gemini:
		return nil
	}
	return fmt.Errorf("unknown protocol %q", proto)
}

// keysListed counts KeysOn's lists (KeysListed).
var keysListed atomic.Int64

// KeysListed is how many times a provider's keys on have been listed in
// this process: a test counts them, not the time a page or request took,
// to say they are listed once and not once a key (@NetRozee on X).
func KeysListed() int64 { return keysListed.Load() }

// AddKey saves one more key for a provider, on: it takes requests after
// the ones before it. It becomes the first when the provider has none.
func AddKey(id, name, key string, proto Protocol) error {
	if err := keyProtocolOK(proto); err != nil {
		return err
	}
	key = strings.TrimSpace(key)
	p, err := Find(id)
	if err != nil {
		return err
	}
	if p.Account != nil {
		return errors.New("a signed-in account has no keys")
	}
	// Nothing pasted: use the vendor's public key when it offers one.
	anon := false
	if key == "" {
		if key = p.AnonymousKey(); key == "" {
			return errors.New("paste the key to add")
		}
		anon = true
	}
	if p.HasKey(key) {
		if anon {
			return fmt.Errorf("%s already has %s, the key its free models answer with none of yours", p.Name, key)
		}
		return fmt.Errorf("%s already has this key", p.Name)
	}
	p.Keys = append(p.Keys, KeyAccount{ID: newKeyID(), Name: strings.TrimSpace(name), Key: key, Protocol: proto})
	return Save(*p)
}

// AnonymousKey is the key the provider is asked with when the user has
// none of their own, "" when it has no such key: OpenCode Zen's public,
// which its free models answer (normalize gives it to a Zen provider
// saved with no key).
func (p Provider) AnonymousKey() string {
	if p.Preset == "opencode-zen" {
		return OpenCodeAnonymousKey
	}
	return ""
}

// HasKey reports whether key is one of the provider's, on or off.
func (p Provider) HasKey(key string) bool {
	return p.Key == key && key != "" || slices.ContainsFunc(p.Keys, func(k KeyAccount) bool { return k.Key == key })
}

// SplitKeys is the keys in text pasted at once: one a line, or separated
// by commas, semicolons or spaces, trimmed of quotes, each once.
func SplitKeys(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == '，' || r == '；' || r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u3000'
	}) {
		f = strings.Trim(f, "\"'`")
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// AllKeys is every key a provider holds, on or off, in the order its
// list shows them, each once: what Copy all keys and `magpie provider
// keys <id> export` give, one a line, for another magpie's Paste several or
// `magpie provider keys <id> add` to take (@emilochen on X: one
// provider's keys from this computer to a magpie in the cloud). Only
// the keys go: their names, protocols and plans are this magpie's.
// A signed-in account has none to give.
func AllKeys(id string) ([]string, error) {
	p, err := Find(id)
	if err != nil {
		return nil, err
	}
	if p.Account != nil {
		return nil, errors.New("a signed-in account has no keys")
	}
	var out []string
	seen := map[string]bool{}
	add := func(k string) {
		if k = strings.TrimSpace(k); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range p.Keys {
		add(k.Key)
	}
	return out, nil
}

// AddKeys imports distinct credentials without changing existing identities.
func AddKeys(id string, keys []string, proto Protocol) (added, had int, err error) {
	if err := keyProtocolOK(proto); err != nil {
		return 0, 0, err
	}
	p, err := Find(id)
	if err != nil {
		return 0, 0, err
	}
	if p.Account != nil {
		return 0, 0, errors.New("a signed-in account has no keys")
	}
	seen := map[string]bool{}
	for _, k := range p.Keys {
		seen[k.Key] = true
	}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if seen[key] {
			had++
			continue
		}
		seen[key] = true
		added++
		p.Keys = append(p.Keys, KeyAccount{ID: newKeyID(), Key: key, Protocol: proto})
	}
	if added == 0 {
		if had > 0 {
			return 0, had, fmt.Errorf("%s already has these keys", p.Name)
		}
		return 0, 0, errors.New("paste the keys to add")
	}
	return added, had, Save(*p)
}

// MaxKeyWeight is the most a key's weight can be.
const MaxKeyWeight = 1000

// keyReadsAtOnce is how many of one provider's keys have their balance,
// plan or limits read from the vendor at once. Every key at once was a
// thousand requests to one relay together for a provider of a thousand
// keys (@NetRozee on X); other providers' keys are read beside them.
const keyReadsAtOnce = 8

// keySlots is one read's slots, keyReadsAtOnce for each provider.
type keySlots struct {
	sync.Mutex
	m map[string]chan struct{}
}

// take waits for a slot of the provider id's, and gives what frees it. A
// read given up on (ctx done) goes on without one, to fail at once.
func (s *keySlots) take(ctx context.Context, id string) (release func()) {
	s.Lock()
	if s.m == nil {
		s.m = map[string]chan struct{}{}
	}
	c := s.m[id]
	if c == nil {
		c = make(chan struct{}, keyReadsAtOnce)
		s.m[id] = c
	}
	s.Unlock()
	select {
	case c <- struct{}{}:
		return func() { <-c }
	case <-ctx.Done():
		return func() {}
	}
}

// WeightOf is the key's weight as Weighted routing counts it: 1 when none.
func (k KeyAccount) WeightOf() int { return max(k.Weight, 1) }

func findKey(p *Provider, ref string) (int, bool) {
	for i, k := range p.Keys {
		if k.ID == ref || keyID(k.Key) == ref {
			return i, true
		}
	}
	return 0, false
}

func editKey(id, ref string, change func(*Provider, int) error) error {
	p, err := Find(id)
	if err != nil {
		return err
	}
	i, ok := findKey(p, ref)
	if !ok {
		return fmt.Errorf("%s has no such key", p.Name)
	}
	if err := change(p, i); err != nil {
		return err
	}
	return Save(*p)
}

func SetKeyProtocol(id, ref string, proto Protocol) error {
	if err := keyProtocolOK(proto); err != nil {
		return err
	}
	return editKey(id, ref, func(p *Provider, i int) error { p.Keys[i].Protocol = proto; return nil })
}

// SetKeyPlan says which of the preset's plans a key is for; empty follows
// the provider's own plan.
func SetKeyPlan(id, ref, plan string) error {
	p, err := Find(id)
	if err != nil {
		return err
	}
	plan = strings.TrimSpace(plan)
	if plan != "" {
		pr := Preset(p.Preset)
		if pr == nil || !pr.KeyPlans {
			return fmt.Errorf("%s's keys are all on one plan", p.Name)
		}
		if !slices.ContainsFunc(pr.Regions, func(r Region) bool { return r.ID == plan }) {
			return fmt.Errorf("%s has no plan %q", pr.Name, plan)
		}
		if r := p.regionOf(pr); r != nil && r.ID == plan {
			plan = ""
		}
	}
	return editKey(id, ref, func(p *Provider, i int) error { p.Keys[i].Plan = plan; return nil })
}

// SetKeyWeight sets a key's share of the requests under Weighted routing;
// 0 takes it back to the default, 1.
func SetKeyWeight(id, keyRef string, weight int) error {
	if weight < 0 || weight > MaxKeyWeight {
		return fmt.Errorf("a key's weight is 0 to %d", MaxKeyWeight)
	}
	p, err := Find(id)
	if err != nil {
		return err
	}
	i, ok := findKey(p, keyRef)
	if !ok {
		return fmt.Errorf("%s has no such key", p.Name)
	}
	if weight == 1 {
		weight = 0 // the default: kept out of the file
	}
	return editKey(id, keyRef, func(p *Provider, _ int) error { p.Keys[i].Weight = weight; return nil })
}

// WithKey is p using key k: at its plan's endpoints and narrowed to its
// protocol when it has one.
func (p Provider) WithKey(k KeyAccount) Provider {
	if k.ID == "" {
		k.ID = p.keyIdentity(k.Key)
	}
	p.setFirst(k)
	p = p.atKeyPlan(k.Plan)
	p.keyView = true
	if k.Protocol != "" {
		if k.Protocol != Chat {
			p.Chat = ""
		}
		if k.Protocol != Responses {
			p.Responses = ""
		}
		if k.Protocol != Anthropic {
			p.Anthropic = ""
		}
		// a custom provider's Gemini API, kept for a key made for it only
		// (a relay's key per protocol, corddis_114 on Discord)
		if k.Protocol != Gemini {
			p.Gemini = ""
		}
	}
	return p
}

// KeyOf returns a key's secret by its stable identity for its editor row.
func KeyOf(id, ref string) (string, error) {
	p, err := Find(id)
	if err != nil {
		return "", err
	}
	i, ok := findKey(p, ref)
	if !ok {
		return "", fmt.Errorf("%s has no such key", p.ID)
	}
	return p.Keys[i].Key, nil
}

// UseKey makes a key first and turns it on, keeping the others in order.
func UseKey(id, ref string) error {
	return editKey(id, ref, func(p *Provider, i int) error {
		k := p.Keys[i]
		k.Off, k.OffUntil = false, ""
		copy(p.Keys[1:i+1], p.Keys[:i])
		p.Keys[0] = k
		return nil
	})
}

// SetKeyOn turns a key on or off. The last key that's on stays on. Either
// way a time it was off until is gone: on is on, off is off until turned
// on again (SetKeyOffFor).
func SetKeyOn(id, ref string, on bool) error { return setKeyOn(id, ref, on, "") }

// setKeyOn is SetKeyOn, the key turned off until the time until (RFC 3339)
// when there is one.
func setKeyOn(id, ref string, on bool, until string) error {
	return editKey(id, ref, func(p *Provider, i int) error {
		if !on && !p.Keys[i].Off && len(p.KeysOn()) == 1 {
			return errors.New("that's the only key in use; turn another on first")
		}
		p.Keys[i].Off, p.Keys[i].OffUntil = !on, ""
		if !on {
			p.Keys[i].OffUntil = until
		}
		return nil
	})
}

// RemoveKey forgets a key. The last key in use stays: turn another on first.
func RemoveKey(id, ref string) error {
	p, err := Find(id)
	if err != nil {
		return err
	}
	i, ok := findKey(p, ref)
	if !ok {
		return fmt.Errorf("%s has no such key", p.Name)
	}
	if !p.Keys[i].Off && len(p.KeysOn()) == 1 {
		return errors.New("that's the only key in use; turn another on before removing it")
	}
	gone := p.Keys[i].Key
	if p.KeyID == p.Keys[i].ID || p.Key == gone {
		p.Key, p.KeyID = "", ""
	}
	p.Keys = slices.Delete(p.Keys, i, i+1)
	if err := Save(*p); err != nil {
		return err
	}
	// Its own account's sign-in goes with it (qianfan_plan.go).
	return forgetQianfanKeys(id, keyID(gone))
}

func RenameKey(id, ref, name string) error {
	return editKey(id, ref, func(p *Provider, i int) error { p.Keys[i].Name = strings.TrimSpace(name); return nil })
}

// AllowsModel applies only explicit key restrictions, to the outbound model.
func (k KeyAccount) AllowsModel(model string) bool {
	return len(k.Models) == 0 || slices.Contains(k.Models, "*") || slices.Contains(k.Models, model)
}

// RemoveKeys forgets several keys at once (361 on Discord: hundreds of
// keys, some dead): those named by id that it has. One key in use always
// stays: removing every key in use is refused.
func RemoveKeys(id string, refs []string) (removed int, err error) {
	var goneIDs []string
	err = func() error {
		p, err := Find(id)
		if err != nil {
			return err
		}
		gone := map[string]bool{}
		for _, r := range refs {
			gone[r] = true
		}
		var kept []KeyAccount
		for _, k := range p.Keys {
			if gone[k.ID] {
				removed++
				goneIDs = append(goneIDs, keyID(k.Key))
				if p.KeyID == k.ID || p.Key == k.Key {
					p.Key, p.KeyID = "", ""
				}
				continue
			}
			kept = append(kept, k)
		}
		if removed == 0 {
			return fmt.Errorf("%s has none of these keys", p.Name)
		}
		p.Keys = kept
		if len(p.KeysOn()) == 0 {
			return errors.New("those are all the keys in use; keep one on")
		}
		return Save(*p)
	}()
	if err != nil {
		return 0, err
	}
	// Their own accounts' sign-ins go with them (qianfan_plan.go).
	return removed, forgetQianfanKeys(id, goneIDs...)
}

// KeyBinding is the quota pools and model scope a key is set to.
type KeyBinding struct {
	PoolRefs []string `json:"poolRefs"`
	Models   []string `json:"models"`
}

// checkBinding validates and cleans one key's pools and models.
func checkBinding(pools []QuotaPool, poolRefs, models []string) (refs, cleaned []string, err error) {
	refs = make([]string, 0, len(poolRefs))
	for _, ref := range poolRefs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			return nil, nil, errors.New("quota pool reference must not be empty")
		}
		if slices.Contains(refs, ref) {
			return nil, nil, fmt.Errorf("duplicate quota pool %q", ref)
		}
		if !slices.ContainsFunc(pools, func(p QuotaPool) bool { return p.ID == ref }) {
			return nil, nil, fmt.Errorf("unknown quota pool %q", ref)
		}
		refs = append(refs, ref)
	}
	cleaned = cleanList(models)
	for _, m := range cleaned {
		if m != "*" && strings.ContainsAny(m, "*?[]") {
			return nil, nil, fmt.Errorf("model %q must be an exact ID or *", m)
		}
	}
	return refs, cleaned, nil
}

func SetKeyBinding(id, ref string, poolRefs []string, models []string) error {
	refs, models, err := checkBinding(QuotaPools(), poolRefs, models)
	if err != nil {
		return err
	}
	return editKey(id, ref, func(p *Provider, i int) error { p.Keys[i].PoolRefs, p.Keys[i].Models = refs, models; return nil })
}

// ApplyKeyBindings sets the pools and models of several keys of p, by key
// id, in memory: all or none, so one bad pick saves nothing. Keys not named
// keep theirs.
func ApplyKeyBindings(p *Provider, bindings map[string]KeyBinding) error {
	pools := QuotaPools()
	keys := append([]KeyAccount(nil), p.Keys...)
	for ref, b := range bindings {
		i, ok := findKey(p, ref)
		if !ok {
			return fmt.Errorf("%s has no such key %q", p.Name, ref)
		}
		refs, models, err := checkBinding(pools, b.PoolRefs, b.Models)
		if err != nil {
			return fmt.Errorf("key %s: %w", ref, err)
		}
		keys[i].PoolRefs, keys[i].Models = refs, models
	}
	p.Keys = keys
	return nil
}

// ReplaceKey rotates a secret, preserving its stable identity, order and
// bindings. Both returned identities are the same, so callers retaining
// account references keep pointing at this key. A repeated secret is a no-op.
func ReplaceKey(id, keyRef, key string) (was, now string, err error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", errors.New("paste the key's new value")
	}
	p, err := Find(id)
	if err != nil {
		return "", "", err
	}
	i, ok := findKey(p, keyRef)
	if !ok {
		return "", "", fmt.Errorf("%s has no such key", p.Name)
	}
	was, now = p.Keys[i].ID, p.Keys[i].ID
	if p.Keys[i].Key == key {
		return was, now, nil
	}
	if p.HasKey(key) {
		return "", "", fmt.Errorf("%s already has this key", p.Name)
	}
	old := p.Keys[i].Key
	p.rememberKeyFingerprint(old, p.Keys[i].ID)
	p.Keys[i].Key = key
	if p.KeyID == p.Keys[i].ID {
		p.Key = key
	}
	if err := Save(*p); err != nil {
		return "", "", err
	}
	// Save moves a Qianfan sign-in by credential fingerprint while preserving
	// every persisted provider setting under the stable identity above.
	return was, now, nil
}
