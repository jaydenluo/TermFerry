package vault

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
)

func (l *Local) TeamIdentity(legacyAccount string, create bool) (ed25519.PrivateKey, error) {
	const account = "identity"
	v := l.Namespace(Team)
	encoded, err := v.retrieve(account, legacyAccount)
	var missing *ErrNotFound
	if create && errors.As(err, &missing) {
		_, key, generateErr := ed25519.GenerateKey(nil)
		if generateErr != nil {
			return nil, generateErr
		}
		// Keep the same public identity even when two app processes initialize together.
		_, err = v.db.Exec(`INSERT INTO credentials(namespace,account,secret) VALUES(?,?,?)
			ON CONFLICT(namespace,account) DO UPDATE SET secret=excluded.secret WHERE credentials.secret IS NULL`,
			Team, account, seal(l.aead, Team, account, base64.RawURLEncoding.EncodeToString(key.Seed())))
		if err != nil {
			return nil, err
		}
		encoded, err = v.stored(account)
	}
	if err != nil {
		return nil, err
	}
	seed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid team identity in local credentials")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
