package hub

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
)

// writeFileAtomic writes via a temp file in the same directory plus a rename,
// so a concurrent reader sees either the old file or the new one, never half.
func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err // callers distinguish os.IsNotExist
	}
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'))
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Slug words: session IDs are meant to be read aloud over a call
// ("join brave-otter-42"), so keep both lists short and unambiguous.
var (
	slugAdjectives = []string{"brave", "calm", "clever", "eager", "fuzzy", "gentle", "happy", "jolly", "keen", "lucky", "mellow", "nimble", "polite", "quiet", "rapid", "sunny", "tidy", "witty"}
	slugAnimals    = []string{"otter", "falcon", "badger", "heron", "lynx", "marmot", "narwhal", "puffin", "quokka", "raven", "seal", "tapir", "urchin", "viper", "walrus", "yak"}
)

func pick(list []string) string {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(list))))
	if err != nil {
		return list[0]
	}
	return list[n.Int64()]
}

// NewSlug generates a short, human-shareable session id like "brave-otter-42".
func NewSlug() string {
	n, err := rand.Int(rand.Reader, big.NewInt(90))
	suffix := int64(10)
	if err == nil {
		suffix = n.Int64() + 10
	}
	return fmt.Sprintf("%s-%s-%d", pick(slugAdjectives), pick(slugAnimals), suffix)
}
