package provider

// A backup carries providers.json's entries as stored, including quota bindings,
// and puts them back on another machine (see internal/backup).

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/yetone/magpie/internal/plugin"
)

// handOver is HandOver: a var so a test can see it asked.
var handOver = HandOver

// Stored is the providers as providers.json keeps them: keys included,
// signed-in accounts only as the model picks the user made for them. A
// file that can't be read is an error, never none: a backup or a sync
// carrying none would take every provider away where it is put back.
func Stored() ([]Provider, error) {
	f, err := read()
	return f.Providers, err
}

// Restore merges providers while retaining this computer's usage configuration.
func Restore(ps []Provider) (added, replaced int, err error) {
	return RestoreConfiguration(ps, nil, nil, nil, false)
}

// StoredGroups is the groups as saved: the user's own, and the found ones
// the user removed. As with Stored, a file that can't be read is an error.
func StoredGroups() ([]Group, error) {
	f, err := read()
	return f.Groups, err
}

// StoredUsageSources returns the usage sources configured.
func StoredUsageSources() []UsageSource { return load().Sources }

// StoredQuotaPools returns the quota pools configured.
func StoredQuotaPools() []QuotaPool { return load().QuotaPools }

// RestoreConfiguration merges a complete configuration before validating any
// references. keyed says the configuration carries credentials: a provider in
// it with none of its own then clears the ones stored here. Without keys
// (keyed false) such a provider retains those already stored here.
func RestoreConfiguration(ps []Provider, gs []Group, sources []UsageSource, pools []QuotaPool, keyed bool) (added, replaced int, err error) {
	f, err := usageConfig()
	if err != nil {
		return 0, 0, err
	}
	if err = backupUsage(&f, sources, pools, false); err != nil {
		return 0, 0, err
	}
	for _, p := range ps {
		p.IconURL = ""
		if p.ID == "" || p.ID != Slug(p.ID) || p.ID == "magpie" {
			continue
		}
		i := slices.IndexFunc(f.Providers, func(x Provider) bool { return x.ID == p.ID })
		if i < 0 {
			p.KeepSelf = false
			f.Providers = append(f.Providers, p)
			added++
			continue
		}
		preserveBackupKeys(&p, f.Providers[i], keyed)
		p.KeepSelf = f.Providers[i].KeepSelf
		p.ThisDevice = p.ThisDevice || f.Providers[i].ThisDevice
		f.Providers[i] = p
		replaced++
	}
	for _, g := range gs {
		if g.ID == "" || g.ID != GroupSlug(g.ID) {
			continue
		}
		g.Auto = false
		if i := slices.IndexFunc(f.Groups, func(x Group) bool { return x.ID == g.ID }); i >= 0 {
			f.Groups[i] = g
		} else {
			f.Groups = append(f.Groups, g)
		}
	}
	if err = validateBackupReferences(f); err != nil {
		return 0, 0, err
	}
	return added, replaced, store(f)
}

// Mirror makes providers and groups exactly the incoming set, as sync
// brings them from another computer. Omitted keys and secrets are kept
// (KeepSecrets, preserveBackupKeys); a keyed configuration holding none
// explicitly clears them. MirrorConfiguration also retains the linked usage
// sources and quota pools. KeepLogin, KeepLoginAs, SwitchOnly, Isolated,
// AutoSwitch, RestartApp and KeepSelf remain this computer's own state: one
// person signs in to a personal account at home and a work account at the
// office. Providers kept here by OnThisDevice (ThisDevice, or loopback-only
// unless SyncLocal) are neither replaced nor removed; their source and pool
// dependencies stay too.
func Mirror(ps []Provider, gs []Group) error { return mirror(ps, gs, false) }

// MirrorKeepingSettings is Mirror with providers already here retaining
// their settings while accepting the other computer's provider list and keys.
func MirrorKeepingSettings(ps []Provider, gs []Group) error { return mirror(ps, gs, true) }

func mirror(ps []Provider, gs []Group, settingsHere bool) error {
	f, err := usageConfig()
	if err != nil {
		return err
	}
	if settingsHere {
		ps = slices.Clone(ps)
		for i := range ps {
			if j := slices.IndexFunc(f.Providers, func(h Provider) bool { return h.ID == ps[i].ID }); j >= 0 {
				ps[i] = WithSettingsOf(ps[i], f.Providers[j])
			}
		}
	}
	return MirrorConfiguration(ps, gs, f.Sources, f.QuotaPools, false)
}

// MirrorConfiguration replaces the complete linked configuration in one write.
// keyed is RestoreConfiguration's: credentials came with the configuration.
func MirrorConfiguration(ps []Provider, gs []Group, sources []UsageSource, pools []QuotaPool, keyed bool) error {
	f, err := usageConfig()
	if err != nil {
		return err
	}
	// Keep the pool and source dependencies of providers that stay here.
	// Compare every incoming occurrence before backupUsage merges by ID.
	pools = slices.Clone(pools)
	sources = slices.Clone(sources)
	for _, p := range f.Providers {
		if !p.OnThisDevice() {
			continue
		}
		for _, k := range p.Keys {
			for _, ref := range k.PoolRefs {
				i := slices.IndexFunc(f.QuotaPools, func(q QuotaPool) bool { return q.ID == ref })
				if i < 0 {
					return fmt.Errorf("provider %s key %s references missing pool %s", p.ID, k.ID, ref)
				}
				local := f.QuotaPools[i]
				found := false
				for _, incoming := range pools {
					if incoming.ID == ref {
						found = true
						if incoming.Name != local.Name || incoming.SourceRef != local.SourceRef || !slices.Equal(incoming.AccountIDs, local.AccountIDs) {
							return fmt.Errorf("pool %s conflicts with this-device provider %s", ref, p.ID)
						}
					}
				}
				if !found {
					pools = append(pools, local)
				}
				i = slices.IndexFunc(f.Sources, func(s UsageSource) bool { return s.ID == local.SourceRef })
				if i < 0 {
					return fmt.Errorf("pool %s references missing source %s", ref, local.SourceRef)
				}
				source := f.Sources[i]
				found = false
				for _, incoming := range sources {
					if incoming.ID == source.ID {
						found = true
						if incoming.Credential == "" && incoming.CredentialEnv == "" {
							incoming.Credential = source.Credential
						}
						if incoming != source {
							return fmt.Errorf("source %s conflicts with this-device provider %s", source.ID, p.ID)
						}
					}
				}
				if !found {
					sources = append(sources, source)
				}
			}
		}
	}
	if err = backupUsage(&f, sources, pools, true); err != nil {
		return err
	}
	here := f.Providers
	f.Providers = nil
	for _, p := range ps {
		p.IconURL = ""
		if p.ID == "" || p.ID != Slug(p.ID) || p.ID == "magpie" {
			continue
		}
		i := slices.IndexFunc(here, func(x Provider) bool { return x.ID == p.ID })
		// a provider kept on this computer isn't replaced by another
		// computer's copy of its id, and one another computer keeps (one
		// on its loopback, from a magpie that still sent it) is not here
		// to be taken in
		if p.OnThisDevice() || (i >= 0 && here[i].OnThisDevice()) {
			continue
		}
		if i >= 0 {
			h := here[i]
			preserveBackupKeys(&p, h, keyed)
			p.KeepLogin, p.KeepLoginAs, p.SwitchOnly, p.RestartApp = h.KeepLogin, h.KeepLoginAs, h.SwitchOnly, h.RestartApp
			p.KeepSelf, p.AutoSwitch, p.AutoSwitchSet = h.KeepSelf, h.AutoSwitch, h.AutoSwitchSet
			p.Isolated = h.Isolated
		} else {
			p.KeepLoginAs = "" // an account signed in on the other computer
			p.Isolated = false // the other computer's Claude Code, not this one's
			p.KeepSelf = false // kept on the other computer, of a magpie that isn't this one
			// automatic switching is turned on here only by a word given here
			p.AutoSwitch, p.AutoSwitchSet = false, false
		}
		f.Providers = append(f.Providers, p)
	}
	for _, h := range here { // those kept here stay, whatever the others have
		if h.OnThisDevice() {
			f.Providers = append(f.Providers, h)
		}
	}
	before := f.Groups
	f.Groups = slices.DeleteFunc(slices.Clone(gs), func(g Group) bool { return g.ID == "" || g.ID != GroupSlug(g.ID) })
	// each as edited on the computer it came from, not here now
	f.stamps = stampGiven
	if err = validateBackupReferences(f); err != nil {
		return err
	}
	if err := store(f); err != nil {
		return err
	}
	// the groups the other computer doesn't have are gone here too
	var gone []string
	for _, g := range before {
		if !g.Hidden && !slices.ContainsFunc(f.Groups, func(n Group) bool { return n.ID == g.ID && !n.Hidden }) {
			gone = append(gone, g.ID)
		}
	}
	groupsGone(gone)
	return nil
}

// PreserveBackupKeys retains omitted credentials without changing key identities.
// keyed says p came with credentials, so one holding none of its own is an
// explicit clear and keeps nothing of h.
func PreserveBackupKeys(p *Provider, h Provider, keyed bool) { preserveBackupKeys(p, h, keyed) }

func preserveBackupKeys(p *Provider, h Provider, keyed bool) {
	keyless := p.Key == "" && !slices.ContainsFunc(p.Keys, func(k KeyAccount) bool { return k.Key != "" })
	if p.SessionToken == "" && p.AccessKeyID != "" && p.AccessKeyID == h.AccessKeyID && p.SecretAccessKey == h.SecretAccessKey {
		p.SessionToken = h.SessionToken
	}
	if keyless && keyed {
		return
	}
	// The provider-wide secrets (balance token, access key pair) belong to the
	// account its selected primary credential signs in to; a spare key shared
	// with this machine's does not make them the same account (KeepSecrets).
	pk := primaryKey(*p)
	sameAccount := keyless || pk != "" && pk == primaryKey(h)
	if keyless {
		p.Headers = maps.Clone(p.Headers)
		for name, value := range h.Headers {
			if _, set := p.Headers[name]; !set && SecretHeader(name) {
				if p.Headers == nil {
					p.Headers = map[string]string{}
				}
				p.Headers[name] = value
			}
		}
	}
	if sameAccount && p.BalanceToken == "" {
		p.BalanceToken = h.BalanceToken
	}
	if sameAccount && p.AccessKeyID == "" && p.SecretAccessKey == "" {
		p.AccessKeyID, p.SecretAccessKey, p.SessionToken = h.AccessKeyID, h.SecretAccessKey, h.SessionToken
	}
	if p.Key == "" && len(p.Keys) == 0 {
		p.Keys = slices.Clone(h.Keys)
	}
	p.Keys = slices.Clone(p.Keys)
	for i := range p.Keys {
		if p.Keys[i].Key == "" {
			if j := slices.IndexFunc(h.Keys, func(k KeyAccount) bool { return k.ID == p.Keys[i].ID }); j >= 0 {
				p.Keys[i].Key = h.Keys[j].Key
			}
		}
	}
	if keyless {
		for _, k := range h.Keys {
			if !slices.ContainsFunc(p.Keys, func(in KeyAccount) bool { return in.ID == k.ID }) {
				p.Keys = append(p.Keys, k)
			}
		}
	}
	p.normalizeKeys()
	// Retain history only for credentials that survived with their identity.
	retained := make(map[string]bool)
	for _, k := range p.Keys {
		if k.Key != "" && slices.ContainsFunc(h.Keys, func(local KeyAccount) bool {
			return strings.EqualFold(local.ID, k.ID) && local.Key == k.Key
		}) {
			retained[strings.ToLower(k.ID)] = true
		}
	}
	if p.KeyBalanceAuth == nil && len(retained) > 0 {
		auth := stableKeySettings(h.Keys, h.KeyBalanceAuth)
		for id, a := range auth {
			if retained[strings.ToLower(id)] {
				if p.KeyBalanceAuth == nil {
					p.KeyBalanceAuth = make(map[string]KeyBalanceAuth)
				}
				p.KeyBalanceAuth[id] = a
			}
		}
	}
	if p.KeyAccessKeys == nil && len(retained) > 0 {
		auth := stableKeySettings(h.Keys, h.KeyAccessKeys)
		for id, a := range auth {
			if retained[strings.ToLower(id)] {
				if p.KeyAccessKeys == nil {
					p.KeyAccessKeys = make(map[string]KeyAccessKey)
				}
				p.KeyAccessKeys[id] = a
			}
		}
	}
	if len(retained) > 0 && len(h.KeyFingerprints) > 0 {
		p.KeyFingerprints = maps.Clone(p.KeyFingerprints)
	}
	for fingerprint, id := range h.KeyFingerprints {
		if !retained[strings.ToLower(id)] && !(id == "" && len(retained) > 0) {
			continue
		}
		if p.KeyFingerprints == nil {
			p.KeyFingerprints = make(map[string]string)
		}
		if incoming, exists := p.KeyFingerprints[fingerprint]; exists && !strings.EqualFold(incoming, id) {
			// An empty identity marks a conflict and bills at the provider rate.
			p.KeyFingerprints[fingerprint] = ""
		} else {
			p.KeyFingerprints[fingerprint] = id
		}
	}
}

func backupUsage(f *file, sources []UsageSource, pools []QuotaPool, mirror bool) error {
	here := f.Sources
	if mirror {
		f.Sources = nil
		f.QuotaPools = nil
	}
	for _, s := range sources {
		if s.Credential == "" && s.CredentialEnv == "" {
			if i := slices.IndexFunc(here, func(x UsageSource) bool { return x.ID == s.ID }); i >= 0 {
				s.Credential = here[i].Credential
			}
		}
		// Missing credentials are intentional in a keyless backup. Validate all
		// other fields without inventing a persisted credential.
		if err := validateSourceFields(s, false); err != nil {
			return fmt.Errorf("source %s: %w", s.ID, err)
		}
		if i := slices.IndexFunc(f.Sources, func(x UsageSource) bool { return x.ID == s.ID }); i >= 0 {
			f.Sources[i] = s
		} else {
			f.Sources = append(f.Sources, s)
		}
	}
	for _, p := range pools {
		if i := slices.IndexFunc(f.QuotaPools, func(x QuotaPool) bool { return x.ID == p.ID }); i >= 0 {
			f.QuotaPools[i] = p
		} else {
			f.QuotaPools = append(f.QuotaPools, p)
		}
	}
	for _, p := range f.QuotaPools {
		if err := validatePool(p, f.Sources); err != nil {
			return err
		}
	}
	return nil
}

func validateBackupReferences(f file) error {
	for _, p := range f.Providers {
		for _, k := range p.Keys {
			for _, ref := range k.PoolRefs {
				if !slices.ContainsFunc(f.QuotaPools, func(q QuotaPool) bool { return q.ID == ref }) {
					return fmt.Errorf("provider %s key %s references missing pool %s", p.ID, k.ID, ref)
				}
			}
		}
	}
	return nil
}

// Carried is the plugins a backup or a sync carries: those added from npm
// or a git repository, on or off as the user left them, with their options:
// without keys, those whose names look like a key are left out, as a
// provider's secret headers are. A plugin added from a file or folder is
// this computer's alone, and a plugin's sign-ins (plugin-auth.json) stay
// here, as a subscription's do. A list that can't be read is an error:
// carried as none, a sync takes every plugin away on the other side, and
// a backup put back has none to install.
func Carried(keys bool) ([]plugin.Entry, error) {
	l, err := plugin.LoadNow()
	if err != nil {
		return nil, err
	}
	var out []plugin.Entry
	for _, e := range l.Plugins {
		if plugin.IsPath(e.Spec) {
			continue
		}
		if !keys {
			e.Options = withoutSecretOptions(e.Options)
		}
		out = append(out, e)
	}
	return out, nil
}

// withoutSecretOptions is opts without the values whose names look like a
// key, at any depth: nil when nothing is left.
func withoutSecretOptions(opts map[string]any) map[string]any {
	var strip func(v any) any
	strip = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, v := range x {
				if !SecretHeader(k) {
					out[k] = strip(v)
				}
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, v := range x {
				out[i] = strip(v)
			}
			return out
		}
		return v
	}
	out, _ := strip(map[string]any(opts)).(map[string]any)
	if len(out) == 0 {
		return nil
	}
	return out
}

// AddPlugins installs the plugins another computer has (Carried) that
// aren't here, the way the Plugins page adds one, and hands each a
// deprecated built-in it serves (HandOver). It never takes a plugin away
// or changes one already here; a removal is davsync's, which tracks the
// plugins both sides had at the last sync. It returns the specs added and why the others couldn't be.
func AddPlugins(ctx context.Context, es []plugin.Entry) (added []string, failed map[string]error) {
	here := map[string]bool{}
	for _, e := range plugin.Load().Plugins {
		here[plugin.Name(e.Spec)] = true
	}
	for _, e := range es {
		if e.Spec == "" || plugin.IsPath(e.Spec) || here[plugin.Name(e.Spec)] {
			continue
		}
		here[plugin.Name(e.Spec)] = true
		// the package that computer installed, as it has it: never
		// taken for a community plugin's name, or held while the
		// community's list can't be read
		got, err := addPluginWith(ctx, e.Spec, addPluginExact)
		if err == nil && e.Off {
			err = plugin.SetOff(got.Spec, true)
		}
		if err == nil && len(e.Options) > 0 {
			err = plugin.SetOptions(got.Spec, e.Options)
		}
		// whether it updates by itself, as the user set it there
		if err == nil && e.AutoUpdate != "" && !plugin.Pinned(got.Spec) {
			err = plugin.SetAutoUpdate(got.Spec, e.AutoUpdate)
		}
		if err != nil {
			if failed == nil {
				failed = map[string]error{}
			}
			failed[plugin.WithoutUser(e.Spec)] = err
			continue
		}
		added = append(added, e.Spec)
	}
	if len(added) > 0 {
		handOver(ctx, false)
	}
	return added, failed
}

// NotSignedIn is the subscriptions among ps (as a backup or a sync brings
// them: their model picks and settings alone) that no account here is
// signed in to: they are listed once one is, and are to be signed in to on
// this computer. A subscription the user removed from magpie is not one.
func NotSignedIn(ps []Provider) []string {
	have := map[string]bool{}
	for _, p := range All() {
		have[p.ID] = true
	}
	return notSignedIn(ps, have)
}

// notSignedIn is NotSignedIn with the ids of the providers here given.
func notSignedIn(ps []Provider, have map[string]bool) []string {
	var out []string
	for _, p := range ps {
		// the same subscription signed in here under its other id (a
		// built-in moved onto its plugin on one computer and not on the
		// other, #1940) is signed in
		if p.ID == "" || !OnlyPicks(p) || p.Hidden || have[p.ID] || have[samePlace(p.ID)] || slices.Contains(out, p.ID) {
			continue
		}
		out = append(out, p.ID)
	}
	return out
}

// OnlyPicks is whether p, as providers.json keeps it, is a subscription's
// model picks and settings alone, with no endpoint or key of its own: it
// is signed in to, never given a key.
func OnlyPicks(p Provider) bool { return !hasEndpoint(normalize(p)) }

// SetThisDevice keeps a provider on this computer, out of sync, or lets it
// sync again (Provider.ThisDevice); one on loopback, kept here without the
// mark, syncs then all the same (SyncLocal).
func SetThisDevice(id string, only bool) error {
	p, err := Find(id)
	if err != nil {
		return err
	}
	p.ThisDevice = only
	p.SyncLocal = !only && p.OnLoopback()
	return Save(*p)
}

// SyncedOnly is the providers and their order without those kept on this
// computer (OnThisDevice): what sync sends out.
func SyncedOnly(ps []Provider, order []string) ([]Provider, []string) {
	here := map[string]bool{}
	out := slices.DeleteFunc(slices.Clone(ps), func(p Provider) bool {
		if p.OnThisDevice() {
			here[p.ID] = true
		}
		return here[p.ID]
	})
	return out, slices.DeleteFunc(slices.Clone(order), func(id string) bool { return here[id] })
}
