package provider

import (
	"slices"

	"github.com/yetone/magpie/internal/lazyre"
)

var secretHeader = lazyre.New(`(?i)auth|key|token|secret|cookie|session|password`)

// SecretHeader reports whether a header or an environment variable by that
// name looks like it holds a key: what a backup without keys leaves empty.
func SecretHeader(name string) bool { return secretHeader.MatchString(name) }

// KeepSecrets is in, as sync brings it over here, with omitted secrets
// kept from here. keyless says the providers part came without credentials:
// stable key identities and bindings stay incoming, their missing secrets
// come from the matching keys here (preserveBackupKeys). A keyed part with
// no credentials is an explicit clear. Provider-wide secrets belong only
// to the account its primary key signs in to, not to a shared spare key.
func KeepSecrets(in, here Provider, keyless bool) Provider {
	if in.SessionToken == "" && in.AccessKeyID != "" && in.AccessKeyID == here.AccessKeyID && in.SecretAccessKey == here.SecretAccessKey {
		in.SessionToken = here.SessionToken
	}
	in.Keys = slices.Clone(in.Keys)
	in.adoptKeyIDs(here.Keys)
	preserveBackupKeys(&in, here, !keyless)
	return in
}

// primaryKey is the credential a provider's account is signed in with: its
// first enabled saved key, else an unsaved constructor's runtime Key. The
// provider-wide secrets (balance token, access key pair) belong to that
// account, not to any spare key it also carries.
func primaryKey(p Provider) string {
	for _, k := range p.Keys {
		if !k.Off && k.Key != "" {
			return k.Key
		}
	}
	return p.Key
}
