package vault

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

const databaseNamespace = "termferry.database-password"
const credentialVersion = 1

func openEncryption(dir string, credentials, database *sql.DB) (cipher.AEAD, error) {
	path := filepath.Join(dir, "credentials.key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// Refuse to generate a replacement for an existing encrypted store.
		checks := []struct {
			db    *sql.DB
			query string
		}{
			{credentials, "SELECT EXISTS(SELECT 1 FROM credentials WHERE typeof(secret)='blob')"},
			{database, "SELECT EXISTS(SELECT 1 FROM database_profiles WHERE typeof(password)='blob')"},
		}
		for _, check := range checks {
			if check.db == nil {
				continue
			}
			var encrypted bool
			if err := check.db.QueryRow(check.query).Scan(&encrypted); err != nil {
				return nil, err
			}
			if encrypted {
				key, err = os.ReadFile(path)
				if err != nil {
					return nil, errors.New("本地凭据加密密钥丢失，请恢复 credentials.key")
				}
				break
			}
		}
		if key == nil {
			key, err = createEncryptionKey(path)
		}
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("本地凭据加密密钥无效")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	return localCipher(key)
}

func localCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func createEncryptionKey(path string) ([]byte, error) {
	key := make([]byte, 32)
	rand.Read(key)
	file, err := os.CreateTemp(filepath.Dir(path), ".credentials-key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(key)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	// Publish the fully written key without replacing a concurrent writer's key.
	if err := os.Link(file.Name(), path); errors.Is(err, os.ErrExist) {
		return os.ReadFile(path)
	} else if err != nil {
		return nil, err
	}
	return key, nil
}

func seal(aead cipher.AEAD, namespace, account, value string) []byte {
	return aead.Seal([]byte{credentialVersion}, nil, []byte(value), []byte(namespace+"\x00"+account))
}

func unseal(aead cipher.AEAD, namespace, account string, value []byte) (string, error) {
	if len(value) < 1 || value[0] != credentialVersion {
		return "", errors.New("本地凭据格式无效")
	}
	plain, err := aead.Open(nil, nil, value[1:], []byte(namespace+"\x00"+account))
	if err != nil {
		return "", errors.New("无法解密本地凭据，请检查 credentials.key")
	}
	return string(plain), nil
}

func (l *Local) SealAgentImages(taskID, images string) []byte {
	return seal(l.aead, "termferry.agent-images", taskID, images)
}

func (l *Local) OpenAgentImages(taskID string, encrypted []byte) (string, error) {
	return unseal(l.aead, "termferry.agent-images", taskID, encrypted)
}

func (l *Local) SealDatabasePassword(id, password string) []byte {
	if password == "" {
		return nil
	}
	return seal(l.aead, databaseNamespace, id, password)
}

func (l *Local) OpenDatabasePassword(id string, encrypted []byte) (string, error) {
	return unseal(l.aead, databaseNamespace, id, encrypted)
}

func (l *Local) migratePlaintext(db *sql.DB, databasePasswords bool) error {
	query := "SELECT namespace, account, secret FROM credentials WHERE typeof(secret)='text'"
	update := "UPDATE credentials SET secret=? WHERE account=? AND namespace=? AND typeof(secret)='text'"
	if databasePasswords {
		query = "SELECT 'termferry.database-password', id, password FROM database_profiles WHERE typeof(password)='text' AND password<>''"
		update = "UPDATE database_profiles SET password=? WHERE id=? AND typeof(password)='text'"
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(query)
	if err != nil {
		return err
	}
	type record struct{ namespace, account, plaintext string }
	var records []record
	for rows.Next() {
		var item record
		if err := rows.Scan(&item.namespace, &item.account, &item.plaintext); err != nil {
			_ = rows.Close()
			return err
		}
		records = append(records, item)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range records {
		encrypted := seal(l.aead, item.namespace, item.account, item.plaintext)
		args := []any{encrypted, item.account}
		if !databasePasswords {
			args = append(args, item.namespace)
		}
		if _, err := tx.Exec(update, args...); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if databasePasswords && len(records) > 0 {
		_, err = db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	return err
}

// SealServerPassword prepares a credential for atomic import with its server.
func (l *Local) SealServerPassword(id, password string) []byte {
	return seal(l.aead, Server, id, password)
}

func (l *Local) SealAIHistory(history string) []byte {
	return seal(l.aead, "termferry.ai-history", "v1", history)
}

func (l *Local) OpenAIHistory(data []byte) (string, error) {
	return unseal(l.aead, "termferry.ai-history", "v1", data)
}
