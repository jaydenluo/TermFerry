package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
)

// Packed archives store optional gzip followed by optional authenticated
// 64 KiB blocks. v2 has a readable manifest. v3 encrypts the manifest too.
// A fresh 128-bit salt gives each archive its own AES-256-GCM key. Nonce 0
// authenticates the manifest including the exact stored length and SHA-256.
// Payload nonces start at 1. Only the last block can be short.
const backupBlockSize = 64 << 10

var errBackupAuthentication = errors.New("备份口令错误或备份已损坏")

func backupCipher(passphrase, salt string) (cipher.AEAD, error) {
	raw, err := hex.DecodeString(salt)
	if err != nil || len(raw) != 16 || passphrase == "" {
		return nil, errBackupAuthentication
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, raw, 600000, 32)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func backupNonce(index uint64) []byte {
	var nonce [12]byte
	binary.BigEndian.PutUint64(nonce[4:], index)
	return nonce[:]
}

type encryptedBackupManifest struct {
	Version    int    `json:"version"`
	Salt       string `json:"salt"`
	Ciphertext []byte `json:"ciphertext"`
}

func (m DatabaseBackupManifest) digestV2() ([]byte, error) {
	m.Seal = ""
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(raw)
	return digest[:], nil
}

// The only cleartext fields in a v3 manifest are the format and KDF salt.
// Both are repeated inside the authenticated data. Nonce zero is reserved
// for this single operation and never used by the streaming block writer.
func (w *backupArchiveWriter) writeManifest(m *DatabaseBackupManifest) error {
	path := filepath.Join(filepath.Dir(w.file.Name()), databaseBackupManifestName)
	if w.blocks == nil {
		if m.Version == 2 {
			digest, err := m.digestV2()
			if err != nil {
				return err
			}
			m.Seal = hex.EncodeToString(digest)
		}
		return writeDatabaseBackupJSON(path, m)
	}
	aead := w.blocks.aead
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	defer clear(raw)
	if len(raw) > databaseBackupManifestMax {
		return errBackupAuthentication
	}
	data := aead.Seal(nil, backupNonce(0), raw, nil)
	m.Seal = hex.EncodeToString(data[len(data)-aead.Overhead():])
	return writeDatabaseBackupJSON(path, encryptedBackupManifest{Version: m.Version, Salt: m.Salt, Ciphertext: data})
}

func canonicalBackupJSON(raw []byte, value any) bool {
	canonical, err := json.MarshalIndent(value, "", "  ")
	return err == nil && bytes.Equal(raw, append(canonical, '\n'))
}

func readBackupManifest(ctx context.Context, raw []byte, passphrase string) (DatabaseBackupManifest, cipher.AEAD, error) {
	var m DatabaseBackupManifest
	var header encryptedBackupManifest
	if err := ctx.Err(); err != nil {
		return m, nil, err
	}
	if json.Unmarshal(raw, &header) != nil || header.Version < 1 || header.Version > 3 {
		return m, nil, errors.New("备份清单无效或版本不兼容")
	}
	if header.Version == 3 {
		if !canonicalBackupJSON(raw, header) {
			return m, nil, errBackupAuthentication
		}
	} else {
		if len(raw) > databaseBackupManifestMax || json.Unmarshal(raw, &m) != nil {
			return m, nil, errors.New("备份清单无效或版本不兼容")
		}
		if m.Version == 1 {
			if m.Seal != "" || m.Salt != "" || m.CompressionLevel != 0 || m.PlainSize != 0 || header.Ciphertext != nil {
				return m, nil, errBackupAuthentication
			}
			return m, nil, nil
		}
		if !canonicalBackupJSON(raw, m) {
			return m, nil, errBackupAuthentication
		}
	}
	var aead cipher.AEAD
	if header.Salt != "" || header.Version == 3 {
		if passphrase == "" {
			return m, nil, errors.New("请输入备份口令")
		}
		var err error
		aead, err = backupCipher(passphrase, header.Salt)
		if err != nil {
			return m, nil, err
		}
		if err := ctx.Err(); err != nil {
			return m, nil, err
		}
	}
	if header.Version == 3 {
		plain, err := aead.Open(nil, backupNonce(0), header.Ciphertext, nil)
		if err != nil {
			return m, nil, errBackupAuthentication
		}
		defer clear(plain)
		if len(plain) > databaseBackupManifestMax || json.Unmarshal(plain, &m) != nil ||
			m.Version != header.Version || m.Salt != header.Salt || m.Seal != "" {
			return DatabaseBackupManifest{}, nil, errBackupAuthentication
		}
		m.Seal = hex.EncodeToString(header.Ciphertext[len(plain):])
	} else {
		digest, err := m.digestV2()
		if err != nil {
			return m, nil, err
		}
		if aead == nil {
			if hex.EncodeToString(digest) != m.Seal {
				return m, nil, errBackupAuthentication
			}
		} else {
			tag, err := hex.DecodeString(m.Seal)
			if err != nil || len(tag) != aead.Overhead() || hex.EncodeToString(tag) != m.Seal {
				return m, nil, errBackupAuthentication
			}
			if _, err := aead.Open(nil, backupNonce(0), tag, digest); err != nil {
				return m, nil, errBackupAuthentication
			}
		}
	}
	if m.PlainSize < 0 || m.CompressionLevel < 0 || m.CompressionLevel > 9 || (m.CompressionLevel == 0 && aead == nil) {
		return m, nil, errBackupAuthentication
	}
	return m, aead, nil
}

type backupBlockWriter struct {
	dst   io.Writer
	aead  cipher.AEAD
	index uint64
	buf   []byte
}

func (w *backupBlockWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	w.index++
	sealed := w.aead.Seal(w.buf[:0], backupNonce(w.index), w.buf, nil)
	w.buf = w.buf[:0]
	_, err := w.dst.Write(sealed)
	return err
}

func (w *backupBlockWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		k := min(backupBlockSize-len(w.buf), len(p))
		w.buf = append(w.buf, p[:k]...)
		n += k
		p = p[k:]
		if len(w.buf) == backupBlockSize {
			if err := w.flush(); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

type backupBlockReader struct {
	src        io.Reader
	aead       cipher.AEAD
	index      uint64
	buf, plain []byte
}

func (r *backupBlockReader) Read(p []byte) (int, error) {
	if len(r.plain) == 0 {
		n, err := io.ReadFull(r.src, r.buf)
		if err != nil && err != io.ErrUnexpectedEOF {
			return 0, err
		}
		r.index++
		r.plain, err = r.aead.Open(r.buf[:0], backupNonce(r.index), r.buf[:n], nil)
		if err != nil {
			return 0, errBackupAuthentication
		}
	}
	n := copy(p, r.plain)
	r.plain = r.plain[n:]
	return n, nil
}

type backupArchiveWriter struct {
	io.Writer
	file   *os.File
	hash   hash.Hash
	gzip   *gzip.Writer
	blocks *backupBlockWriter
}

func (input DatabaseBackupInput) packed() bool {
	return input.CompressionLevel != 0 || input.Passphrase != ""
}

func (input DatabaseBackupInput) validateArchiveOptions() error {
	if input.CompressionLevel < 0 || input.CompressionLevel > gzip.BestCompression {
		return errors.New("备份压缩等级必须为 0 至 9")
	}
	return nil
}

func newBackupArchiveWriter(dir string, input DatabaseBackupInput, m *DatabaseBackupManifest) (*backupArchiveWriter, error) {
	if err := input.validateArchiveOptions(); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, databaseBackupPayloadName(m.Engine)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	w := &backupArchiveWriter{file: file, hash: sha256.New()}
	w.Writer = io.MultiWriter(file, w.hash)
	if input.packed() {
		m.Version = 2
		m.CompressionLevel = input.CompressionLevel
	}
	if input.Passphrase != "" {
		m.Version = 3
		var salt [16]byte
		rand.Read(salt[:])
		m.Salt = hex.EncodeToString(salt[:])
		aead, err := backupCipher(input.Passphrase, m.Salt)
		if err != nil {
			file.Close()
			return nil, err
		}
		w.blocks = &backupBlockWriter{dst: w.Writer, aead: aead, buf: make([]byte, 0, backupBlockSize+aead.Overhead())}
		w.Writer = w.blocks
	}
	if input.CompressionLevel != 0 {
		w.gzip, err = gzip.NewWriterLevel(w.Writer, input.CompressionLevel)
		if err != nil {
			file.Close()
			return nil, err
		}
		w.Writer = w.gzip
	}
	return w, nil
}

func (w *backupArchiveWriter) finish(m *DatabaseBackupManifest, size int64, err error) error {
	if err == nil && w.gzip != nil {
		err = w.gzip.Close()
	}
	if err == nil && w.blocks != nil {
		err = w.blocks.flush()
	}
	stat, statErr := w.file.Stat()
	if err = errors.Join(err, statErr, w.file.Sync(), w.file.Close()); err != nil {
		return err
	}
	m.Files = []DatabaseBackupFile{{Name: filepath.Base(w.file.Name()), Size: stat.Size(), SHA256: hex.EncodeToString(w.hash.Sum(nil))}}
	if m.Version >= 2 {
		m.PlainSize = size
	}
	return w.writeManifest(m)
}

func (m DatabaseBackupManifest) decodeArchive(src io.Reader, aead cipher.AEAD) (io.Reader, error) {
	if aead != nil {
		src = &backupBlockReader{src: src, aead: aead, buf: make([]byte, backupBlockSize+aead.Overhead())}
	}
	if m.CompressionLevel != 0 {
		return gzip.NewReader(src)
	}
	return src, nil
}
