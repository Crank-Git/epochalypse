package backup

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"filippo.io/age"
	"github.com/Crank-Git/epochalypse/internal/capsule"
	"github.com/Crank-Git/epochalypse/internal/countdown"
	"github.com/Crank-Git/epochalypse/internal/installation"
	"github.com/Crank-Git/epochalypse/internal/owner"
	"github.com/Crank-Git/epochalypse/internal/window"
	bolt "go.etcd.io/bbolt"
)

func installationSource(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"state", "config", "keys", "tls"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range []struct{ name, zone string }{{"window", "windows.example."}, {"countdown", "events.example."}} {
		key := dns.NewDNSKEY(pair.zone, dns.ECDSAP256SHA256)
		key.Flags = 257
		key.Hdr.TTL = 60
		private, err := key.Generate(256)
		if err != nil {
			t.Fatal(err)
		}
		writeInstallationFile(t, root, "keys/"+pair.name+".private", []byte(key.PrivateKeyString(private)))
		writeInstallationFile(t, root, "keys/"+pair.name+".key", []byte(key.String()))
	}
	installationTLS(t, root)
	installationState(t, root)
	return root
}

func installationTLS(t *testing.T, root string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{DNSNames: []string{"main.example"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeInstallationFile(t, root, "tls/fullchain.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	writeInstallationFile(t, root, "tls/private.pem", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))
}

func installationState(t *testing.T, root string) {
	t.Helper()
	writeInstallationFile(t, root, "config/main.json", []byte(`{"version":1,"zone":"windows.example.","countdown_zone":"events.example.","nameserver":"ns.example.","public_url":"https://main.example"}`))
	o, err := owner.Open(filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Initialize([]byte("synthetic backup password")); err != nil {
		t.Fatal(err)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := installation.Open(filepath.Join(root, "state"), installation.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := window.LoadSigner("windows.example.", filepath.Join(root, "keys/window.private"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := window.Attach(db, signer); err != nil {
		t.Fatal(err)
	}
	if _, err := capsule.Attach(db, capsule.DefaultPlaintextLimit); err != nil {
		t.Fatal(err)
	}
	if _, err := countdown.Attach(db, "events.example."); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeInstallationFile(t *testing.T, root, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func installationArchive(t *testing.T, change func(string)) Archive {
	t.Helper()
	root := installationSource(t)
	if change != nil {
		change(root)
	}
	a := Archive{Version: 1, Commit: strings.Repeat("a", 40), CreatedAt: time.Now().UTC(), MaxObjects: 100, QuotaBytes: 1 << 30}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path)) // #nosec G304 -- The fixture creates every allowlisted path.
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		a.Files = append(a.Files, File{Path: path, UID: os.Getuid(), GID: os.Getgid(), SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data)), SourcePath: filepath.Join(root, path)})
	}
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var ciphertext bytes.Buffer
	if err := Seal(context.Background(), &ciphertext, a, identity.Recipient(), testLimits(t)); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), &ciphertext, identity, testLimits(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	return opened
}

func restoreDestination(t *testing.T, a Archive) Destination {
	t.Helper()
	return Destination{Path: filepath.Join(t.TempDir(), "restored"), Commit: a.Commit, UID: os.Getuid(), GID: os.Getgid()}
}

func TestInstallPublishesAuthenticatedInstallation(t *testing.T) {
	a := installationArchive(t, nil)
	destination := restoreDestination(t, a)
	if err := a.Install(context.Background(), destination, testLimits(t)); err != nil {
		t.Fatal(err)
	}
	for _, file := range a.Files {
		data, err := os.ReadFile(filepath.Join(destination.Path, file.Path))
		if err != nil || !bytes.Equal(data, readContent(t, file)) {
			t.Fatalf("installed file differs: %v", err)
		}
	}
}

func TestInstallRejectsInvalidStateBeforePublication(t *testing.T) {
	for _, name := range []string{"settings", "key", "tls", "owner", "installation"} {
		t.Run(name, func(t *testing.T) {
			a := installationArchive(t, func(root string) {
				path := map[string]string{"settings": "config/main.json", "key": "keys/window.private", "tls": "tls/private.pem", "owner": "state/v1/owner.db", "installation": "state/v1/windows.db"}[name]
				writeInstallationFile(t, root, path, []byte("synthetic invalid secret"))
			})
			destination := restoreDestination(t, a)
			if err := a.Install(context.Background(), destination, testLimits(t)); err == nil {
				t.Fatal("restore installs invalid authenticated state")
			} else if strings.Contains(err.Error(), "synthetic invalid secret") {
				t.Fatal("restore error exposes stored content")
			}
			if _, err := os.Lstat(destination.Path); !os.IsNotExist(err) {
				t.Fatal("restore leaves invalid destination")
			}
		})
	}
}

func TestInstallRequiresMatchingExecutableCommit(t *testing.T) {
	a := installationArchive(t, nil)
	destination := restoreDestination(t, a)
	destination.Commit = strings.Repeat("b", 40)
	if err := a.Install(context.Background(), destination, testLimits(t)); err == nil {
		t.Fatal("restore accepts a different executable commit")
	}
}

func TestRestoreAcceptsContentAboveTheCurrentUploadLimit(t *testing.T) {
	a := installationArchive(t, func(root string) {
		writeInstallationFile(t, root, "config/main.json", []byte(`{"version":1,"zone":"windows.example.","countdown_zone":"events.example.","nameserver":"ns.example.","public_url":"https://main.example","capsule_plaintext_limit":16}`))
		store, err := capsule.Open(filepath.Join(root, "state"), installation.DefaultLimits(), 64)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		if _, err := store.Create(capsule.Input{Mode: capsule.ServerHeld, Kind: capsule.File, ReleaseAt: now.Add(time.Hour)}, bytes.NewReader(make([]byte, 64)), now); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	})
	if err := a.Install(context.Background(), restoreDestination(t, a), testLimits(t)); err != nil {
		t.Fatalf("a lower upload limit blocks recovery of retained content: %v", err)
	}
}

const windowsOnlySettings = `{"version":1,"zone":"windows.example.","nameserver":"ns.example.","public_url":"https://main.example"}`

func removeZoneKeys(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.Remove(filepath.Join(root, "keys", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackupAcceptsEachSupportedZoneShape(t *testing.T) {
	windowKeys, countdownKeys := []string{"window.private", "window.key"}, []string{"countdown.private", "countdown.key"}
	for _, test := range []struct {
		name, settings string
		remove         []string
	}{
		{"windows only", windowsOnlySettings, countdownKeys},
		{"countdowns only", `{"version":1,"countdown_zone":"events.example.","nameserver":"ns.example.","public_url":"https://main.example"}`, windowKeys},
		{"capsules only", `{"version":1,"public_url":"https://main.example"}`, append(windowKeys, countdownKeys...)},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := installationSource(t)
			writeInstallationFile(t, root, "config/main.json", []byte(test.settings))
			removeZoneKeys(t, root, test.remove...)
			if test.name != "windows only" {
				removeWindowState(t, root)
			}
			limits := testLimits(t)
			a, err := Snapshot(context.Background(), Source{Root: root, Commit: strings.Repeat("a", 40), MaxObjects: 100, QuotaBytes: 1 << 30}, limits)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Close() }()
			if err := a.Validate(context.Background(), limits); err != nil {
				t.Fatal(err)
			}
			opened := reopen(t, a)
			if err := opened.Install(context.Background(), restoreDestination(t, opened), limits); err != nil {
				t.Fatal(err)
			}
			if len(opened.Files) != len(paths)-len(test.remove) {
				t.Fatalf("restored files: %d", len(opened.Files))
			}
		})
	}
}

func reopen(t *testing.T, a Archive) Archive {
	t.Helper()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	var encrypted bytes.Buffer
	if err := Seal(context.Background(), &encrypted, a, identity.Recipient(), testLimits(t)); err != nil {
		t.Fatal(err)
	}
	opened, err := Open(context.Background(), &encrypted, identity, testLimits(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	return opened
}

func removeWindowState(t *testing.T, root string) {
	t.Helper()
	db, err := bolt.Open(filepath.Join(root, "state/v1/windows.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		for _, name := range []string{installation.WindowsBucket, installation.ObservationsBucket, installation.ConfigurationBucket} {
			if err := tx.DeleteBucket([]byte(name)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRejectsAnInstallationThatCannotStart(t *testing.T) {
	for _, test := range []struct {
		name, settings string
		remove         []string
	}{
		{"half pair", windowsOnlySettings, []string{"countdown.key"}},
		{"zone without keys", "", []string{"countdown.private", "countdown.key"}},
		{"windows without a zone", `{"version":1,"public_url":"https://main.example"}`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := installationSource(t)
			if test.settings != "" {
				writeInstallationFile(t, root, "config/main.json", []byte(test.settings))
			}
			removeZoneKeys(t, root, test.remove...)
			limits := testLimits(t)
			a, err := Snapshot(context.Background(), Source{Root: root, Commit: strings.Repeat("a", 40), MaxObjects: 100, QuotaBytes: 1 << 30}, limits)
			if err == nil {
				defer func() { _ = a.Close() }()
				err = a.Validate(context.Background(), limits)
			}
			if err == nil {
				t.Fatal("backup accepts an installation that cannot start")
			}
		})
	}
}
