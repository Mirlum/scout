package redact

// La clave local de hash (§6.2, ADR-0009): 32 bytes generados con crypto/rand
// en el primer arranque; guardados en <datadir>/hash.key con permisos de
// solo-usuario (0600 en POSIX; ACL restrictiva en Windows). La clave NUNCA
// viaja: no está en el buffer, ni en logs, ni en sync_outbox, ni en backups
// del buffer (R8). En meta.hash_key_id va SOLO la huella SHA-256 de la clave.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
)

// KeyBytes: la clave local son 32 bytes (§6.2).
const KeyBytes = 32

// hashTruncateBytes: truncado de los hashes derivados (§6.2): project_hash =
// HMAC-SHA256 truncado a "hex 16 bytes" (32 caracteres hex); hash_key_id =
// huella SHA-256 de la clave, igualmente truncada.
const hashTruncateBytes = 16

// ErrNoKey: la clave no existe todavía (no es error fatal: quien llama decide
// si es primer arranque y debe generarla con LoadOrCreate).
var ErrNoKey = errors.New("redact: hash.key no existe todavía (primer arranque)")

// Key es la clave local de hash en memoria. bytes no se serializa a ningún
// formato externo salvo hash.key en el primer arranque.
type Key struct {
	path  string
	bytes []byte
}

// LoadOrCreate carga la clave de path o la genera con crypto/rand en el
// primer uso (§6.2), con permisos de solo-usuario. Idempotente: si la clave
// ya existe, se devuelve tal cual (no se rota silenciosamente, R8).
func LoadOrCreate(path string) (*Key, error) {
	k, err := Load(path)
	if err == nil {
		return k, nil
	}
	if !errors.Is(err, ErrNoKey) {
		return nil, err
	}
	raw := make([]byte, KeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("redact: generando clave local (crypto/rand): %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("redact: creando %s: %w", path, err)
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return nil, fmt.Errorf("redact: escribiendo %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, fmt.Errorf("redact: sync de %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("redact: cerrando %s: %w", path, err)
	}
	if err := protectKeyFile(path); err != nil {
		return nil, fmt.Errorf("redact: restringiendo permisos de %s: %w", path, err)
	}
	return &Key{path: path, bytes: raw}, nil
}

// Load carga la clave existente. Devuelve ErrNoKey si el archivo no existe y
// un error claro si la longitud no es la del diseño (32 bytes, §6.2).
func Load(path string) (*Key, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoKey
		}
		return nil, fmt.Errorf("redact: leyendo %s: %w", path, err)
	}
	if len(raw) != KeyBytes {
		return nil, fmt.Errorf("redact: %s tiene %d bytes, want %d — clave local corrupta (R8: los project_hash existentes dejan de correlacionar)", path, len(raw), KeyBytes)
	}
	return &Key{path: path, bytes: raw}, nil
}

// Path es la ruta del archivo de la clave.
func (k *Key) Path() string { return k.path }

// Fingerprint devuelve hash_key_id (§6.2, R8): huella SHA-256 de la clave,
// truncada (hex de 16 bytes). Va SOLO en meta.hash_key_id: nunca la clave.
func (k *Key) Fingerprint() string {
	sum := sha256.Sum256(k.bytes)
	return hex.EncodeToString(sum[:hashTruncateBytes])
}

// HMACProject calcula project_hash (§6.2): HMAC-SHA256(value, clave_local)
// truncado (hex de 16 bytes = 32 caracteres hex). Correlabilidad local:
// mismo proyecto → mismo hash; irreversibilidad externa: la clave nunca sale
// del host (ADR-0009).
func (k *Key) HMACProject(value string) string {
	mac := hmac.New(sha256.New, k.bytes)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil)[:hashTruncateBytes])
}
