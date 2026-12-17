package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/habitat-network/habitat/internal/encrypt"
)

func main() {
	// By default emit a 32-byte base64 secret (pds_cred_encrypt_key, oauth_*_secret).
	// -p256 instead emits a multibase-encoded P-256 private key (space_signing_key).
	p256 := flag.Bool(
		"p256",
		false,
		"generate a multibase-encoded P-256 private key instead of a secret",
	)
	// -keyset emits a base64 Tink keyset (credential_keyset).
	// -rotate-keyset <base64> emits that keyset with a new primary key added.
	// The new key is primary at once, so the rotated keyset must reach every
	// pear instance before any relies on it: an instance on the old keyset
	// cannot open what the new key seals.
	newKeyset := flag.Bool("keyset", false, "generate a base64 Tink keyset (credential_keyset)")
	rotate := flag.String(
		"rotate-keyset",
		"",
		"add a new primary key to the given base64 Tink keyset and print it; "+
			"deploy the result to every pear instance before relying on the new key",
	)
	flag.Parse()

	if err := run(*p256, *newKeyset, *rotate); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(p256, newKeyset bool, rotate string) error {
	if newKeyset && rotate != "" {
		return errors.New("-keyset and -rotate-keyset are mutually exclusive")
	}
	if newKeyset {
		ks, err := encrypt.GenerateKeyset()
		if err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(ks))
		return nil
	}
	if rotate != "" {
		old, err := base64.StdEncoding.DecodeString(rotate)
		if err != nil {
			return fmt.Errorf("decode keyset: %w", err)
		}
		ks, err := encrypt.RotateKeyset(old)
		if err != nil {
			return err
		}
		fmt.Println(base64.StdEncoding.EncodeToString(ks))
		return nil
	}
	if p256 {
		key, err := atcrypto.GeneratePrivateKeyP256()
		if err != nil {
			return err
		}
		fmt.Println(key.Multibase())
		return nil
	}
	key, err := encrypt.GenerateKey()
	if err != nil {
		return err
	}
	fmt.Println(key)
	return nil
}
