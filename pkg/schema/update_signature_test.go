package schema

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The RFC 8032 §7.1 test vectors TEST 1 to TEST 3: secret key, public key,
// message, signature.
var rfc8032Vectors = []struct{ secret, public, message, signature string }{
	{
		"9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60",
		"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a",
		"",
		"e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e065224901555fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b",
	},
	{
		"4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb",
		"3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c",
		"72",
		"92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00",
	},
	{
		"c5aa8df43f9f837bedb7442f31dcb7b166d38535076f094b85ce3a2e0b4458f7",
		"fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025",
		"af82",
		"6291d657deec24024827e69c3abe01a30ce548a284743a445e3680d7db5ac3ac18ff9b538d16f290ae67f760984dc6594a7c15e9716ed28dc027beceea1ec40a",
	},
}

// The fixture test key (testdata/update-feed-TEST-KEY-never-trusted.seed):
// its public key and key_id, pinned. internal/updatekeys refuses this key.
const (
	updateTestKeyPublic = "555ffb032524b6c1b09c5f30c95b97f64c46bb9933c7fa96a1d3e8786e78ef24"
	updateTestKeyID     = "55d5756922a9b4eb"
)

// The SHA-256 of testdata/update-feed-v1.json and the signing message for
// it, pinned: a change to either is a change to the frozen v1 format.
const (
	updateFixtureFeedSHA256 = "9b223fa915ccfb674ebba7ef2fa1a9aeadf0577a563782fa1be23c85a90f45ff"
	// "conch-update-feed-v1" in ASCII, 0x00, the digest above.
	updateFixtureMessage = "636f6e63682d7570646174652d666565642d7631" + "00" + updateFixtureFeedSHA256
	// RFC 8032 TEST 1's key signing updateFixtureMessage: a vector the
	// desktop verifier (#2902) can check itself against without Go.
	updateFixtureRFC8032Signature = "68ddcec3a00cd324e2fe3a0cb738c9bcf9d658c64af4d6809dc9395ae7ea8db5441b1c33600cf35b2a226ba6a468bf0b70ffb225968e2c35a4c3e7d1ca4e5404"
)

func hexBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func updateTestKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	var seed string
	for _, line := range strings.Split(string(readUpdateFixture(t, "update-feed-TEST-KEY-never-trusted.seed")), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			seed = line
		}
	}
	return ed25519.NewKeyFromSeed(hexBytes(t, seed))
}

func rfc8032Key(t *testing.T, i int) ed25519.PrivateKey {
	t.Helper()
	return ed25519.NewKeyFromSeed(hexBytes(t, rfc8032Vectors[i].secret))
}

func keySet(keys ...ed25519.PrivateKey) map[string]ed25519.PublicKey {
	set := make(map[string]ed25519.PublicKey, len(keys))
	for _, k := range keys {
		pub := k.Public().(ed25519.PublicKey)
		set[UpdateKeyID(pub)] = pub
	}
	return set
}

func encodeSigs(t *testing.T, sigs ...UpdateFeedSignatureV1) []byte {
	t.Helper()
	b, err := json.Marshal(UpdateFeedSignaturesV1{Type: UpdateFeedSignaturesTypeList, Version: UpdateFeedSignaturesVersion, Signatures: sigs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sign(t *testing.T, feed []byte, key ed25519.PrivateKey) UpdateFeedSignatureV1 {
	t.Helper()
	s, err := SignUpdateFeed(feed, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestUpdateFeedSignaturesGolden(t *testing.T) {
	assertGoldenFixture(t, "update-feed-v1.json.sigs", func() any { return new(UpdateFeedSignaturesV1) })
	list, err := ParseUpdateFeedSignaturesV1(readUpdateFixture(t, "update-feed-v1.json.sigs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Signatures) != 1 || list.Signatures[0].KeyID != updateTestKeyID {
		t.Fatalf("fixture signature list = %+v", list)
	}
}

func TestUpdateFeedFixtureVerifies(t *testing.T) {
	key := updateTestKey(t)
	pub := key.Public().(ed25519.PublicKey)
	if got := hex.EncodeToString(pub); got != updateTestKeyPublic {
		t.Fatalf("test key public = %s, want %s", got, updateTestKeyPublic)
	}
	if got := UpdateKeyID(pub); got != updateTestKeyID {
		t.Fatalf("test key key_id = %s, want %s", got, updateTestKeyID)
	}
	feed := readUpdateFixture(t, "update-feed-v1.json")
	sigs := readUpdateFixture(t, "update-feed-v1.json.sigs")
	if err := VerifyUpdateFeed(feed, sigs, keySet(key)); err != nil {
		t.Fatal(err)
	}
	// Ed25519 signing is deterministic, so signing again gives the fixture.
	if again := sign(t, feed, key); !bytes.Contains(sigs, []byte(again.Signature)) {
		t.Fatal("re-signing the fixture feed does not give the fixture signature")
	}
}

func TestUpdateFeedSigningMessage(t *testing.T) {
	feed := readUpdateFixture(t, "update-feed-v1.json")
	if got := hex.EncodeToString(sha256Of(feed)); got != updateFixtureFeedSHA256 {
		t.Fatalf("fixture feed SHA-256 = %s, want %s", got, updateFixtureFeedSHA256)
	}
	msg := UpdateFeedSigningMessage(feed)
	if got := hex.EncodeToString(msg); got != updateFixtureMessage {
		t.Fatalf("signing message = %s, want %s", got, updateFixtureMessage)
	}
	if len(msg) != 53 || string(msg[:20]) != "conch-update-feed-v1" || msg[20] != 0 {
		t.Fatalf("signing message is not domain || 0x00 || SHA-256: %x", msg)
	}
	// An empty feed still has a message; VerifyUpdateFeed refuses it anyway.
	if got := UpdateFeedSigningMessage(nil); len(got) != 53 {
		t.Fatalf("message for no bytes is %d bytes", len(got))
	}
}

func sha256Of(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func TestUpdateFeedRFC8032(t *testing.T) {
	for i, v := range rfc8032Vectors {
		key := rfc8032Key(t, i)
		pub := key.Public().(ed25519.PublicKey)
		if hex.EncodeToString(pub) != v.public {
			t.Fatalf("TEST %d: public key mismatch", i+1)
		}
		sig := ed25519.Sign(key, hexBytes(t, v.message))
		if hex.EncodeToString(sig) != v.signature {
			t.Fatalf("TEST %d: signature mismatch", i+1)
		}
		if !ed25519.Verify(pub, hexBytes(t, v.message), sig) {
			t.Fatalf("TEST %d: does not verify", i+1)
		}
	}
	// TEST 1's key through VerifyUpdateFeed, with its signature over the
	// fixture's signing message pinned.
	feed := readUpdateFixture(t, "update-feed-v1.json")
	key := rfc8032Key(t, 0)
	s := sign(t, feed, key)
	if s.Signature != updateFixtureRFC8032Signature {
		t.Fatalf("RFC 8032 TEST 1 key over the fixture message = %s, want %s", s.Signature, updateFixtureRFC8032Signature)
	}
	if !ed25519.Verify(key.Public().(ed25519.PublicKey), hexBytes(t, updateFixtureMessage), hexBytes(t, s.Signature)) {
		t.Fatal("the pinned vector does not verify over the pinned message")
	}
	if err := VerifyUpdateFeed(feed, encodeSigs(t, s), keySet(key)); err != nil {
		t.Fatal(err)
	}
}

// malleate adds the group order L to a signature's S, giving the other
// encoding of the same scalar that a lax verifier would also accept.
func malleate(t *testing.T, sigHex string) string {
	t.Helper()
	sig := hexBytes(t, sigHex)
	l, _ := new(big.Int).SetString("7237005577332262213973186563042994240857116359379907606001950938285454250989", 10)
	le := slices.Clone(sig[32:])
	slices.Reverse(le)
	s := new(big.Int).SetBytes(le)
	s.Add(s, l)
	be := s.FillBytes(make([]byte, 32))
	slices.Reverse(be)
	return hex.EncodeToString(append(slices.Clone(sig[:32]), be...))
}

func TestVerifyUpdateFeed(t *testing.T) {
	feed := readUpdateFixture(t, "update-feed-v1.json")
	other := readUpdateFixture(t, "update-feed-v1-linux.json")
	trusted, backup, stranger := updateTestKey(t), rfc8032Key(t, 1), rfc8032Key(t, 2)
	keys := keySet(trusted, backup)
	good := sign(t, feed, trusted)
	goodBackup := sign(t, feed, backup)
	unknown := sign(t, feed, stranger)
	wrongFeed := sign(t, other, trusted)

	accepted := []struct {
		name string
		sigs []byte
		keys map[string]ed25519.PublicKey
	}{
		{"one trusted signature", encodeSigs(t, good), keys},
		{"the backup key alone", encodeSigs(t, goodBackup), keys},
		{"an unknown key, then a trusted one", encodeSigs(t, unknown, good), keys},
		{"a trusted one, then an unknown key", encodeSigs(t, good, unknown), keys},
		{"both trusted keys (a rotation)", encodeSigs(t, good, goodBackup), keys},
		{"only the old key trusted, both signed", encodeSigs(t, good, goodBackup), keySet(trusted)},
		{"only the new key trusted, both signed", encodeSigs(t, good, goodBackup), keySet(backup)},
		{"a bad trusted signature beside a good one", encodeSigs(t, wrongFeed, goodBackup), keys},
		{"the signature cap", encodeSigs(t, unknown, sign(t, feed, rfc8032Key(t, 0)), u(t, 3), u(t, 4), u(t, 5), u(t, 6), u(t, 7), good), keys},
	}
	for _, tc := range accepted {
		t.Run("accepts/"+tc.name, func(t *testing.T) {
			if err := VerifyUpdateFeed(feed, tc.sigs, tc.keys); err != nil {
				t.Fatal(err)
			}
		})
	}

	nine := []UpdateFeedSignatureV1{good}
	for i := range 8 {
		nine = append(nine, u(t, i+10))
	}
	withEntry := func(e UpdateFeedSignatureV1) []byte { return encodeSigs(t, good, e) }
	misfiled := map[string]ed25519.PublicKey{UpdateKeyID(backup.Public().(ed25519.PublicKey)): trusted.Public().(ed25519.PublicKey)}
	padded := encodeSigs(t, good)
	padded = append(padded[:len(padded)-1], append(bytes.Repeat([]byte(" "), UpdateFeedSignaturesMaxBytes), '}')...)

	refused := []struct {
		name string
		feed []byte
		sigs []byte
		keys map[string]ed25519.PublicKey
	}{
		// The key set.
		{"no key set", feed, encodeSigs(t, good), nil},
		{"an empty key set", feed, encodeSigs(t, good), map[string]ed25519.PublicKey{}},
		{"a key filed under another key_id", feed, encodeSigs(t, good), misfiled},
		{"a short key", feed, encodeSigs(t, good), map[string]ed25519.PublicKey{updateTestKeyID: trusted.Public().(ed25519.PublicKey)[:31]}},

		// The feed bytes.
		{"an empty feed", nil, encodeSigs(t, good), keys},
		{"a feed over the cap", append(bytes.Clone(feed), make([]byte, UpdateFeedMaxBytes)...), encodeSigs(t, good), keys},
		{"a feed changed after signing", flip(feed, len(feed)/2), encodeSigs(t, good), keys},
		{"a feed's first byte changed", flip(feed, 0), encodeSigs(t, good), keys},
		{"a feed's last byte changed", flip(feed, len(feed)-1), encodeSigs(t, good), keys},
		{"a feed with its newline dropped", feed[:len(feed)-1], encodeSigs(t, good), keys},
		{"a feed with a byte appended", append(bytes.Clone(feed), ' '), encodeSigs(t, good), keys},
		{"another feed's signature", feed, encodeSigs(t, wrongFeed), keys},

		// Which keys signed.
		{"an unknown key alone", feed, encodeSigs(t, unknown), keys},
		{"a valid signature filed under an unknown key_id", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: "0000000000000000", Signature: good.Signature}), keys},
		{"a trusted key's signature filed under the other trusted key", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: goodBackup.KeyID, Signature: good.Signature}), keys},
		{"a signature over the raw feed, not the message", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: hex.EncodeToString(ed25519.Sign(trusted, feed))}), keys},
		{"a signature over the bare digest, without the domain", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: hex.EncodeToString(ed25519.Sign(trusted, sha256Of(feed)))}), keys},

		// Malformed signatures.
		{"a malleated signature", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: malleate(t, good.Signature)}), keys},
		{"a truncated signature", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: good.Signature[:126]}), keys},
		{"a signature one hex digit short", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: good.Signature[:127]}), keys},
		{"a signature too long", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: good.Signature + "00"}), keys},
		{"an uppercase signature", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: strings.ToUpper(good.Signature)}), keys},
		{"a base64 signature", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: "n1uThzCpU0g6aytOBCnqHkBpO/S3s9vrwge9qE/DBbG9sFB8Ul9SkCcuJ7b5uQ252jmlciKLO3O6ufGr8Kq6Bg=="}), keys},
		{"an all-zero signature", feed, encodeSigs(t, UpdateFeedSignatureV1{KeyID: good.KeyID, Signature: strings.Repeat("0", 128)}), keys},

		// Malformed entries refuse the whole list, even beside a good one.
		{"a malformed entry beside a good one", feed, withEntry(UpdateFeedSignatureV1{KeyID: unknown.KeyID, Signature: "zz"}), keys},
		{"a key_id too short", feed, withEntry(UpdateFeedSignatureV1{KeyID: unknown.KeyID[:15], Signature: unknown.Signature}), keys},
		{"an uppercase key_id", feed, withEntry(UpdateFeedSignatureV1{KeyID: strings.ToUpper(unknown.KeyID), Signature: unknown.Signature}), keys},
		{"an empty key_id", feed, withEntry(UpdateFeedSignatureV1{Signature: unknown.Signature}), keys},
		{"a full-length key_id", feed, withEntry(UpdateFeedSignatureV1{KeyID: hex.EncodeToString(sha256Of(stranger.Public().(ed25519.PublicKey))), Signature: unknown.Signature}), keys},
		{"the same key_id twice", feed, encodeSigs(t, good, good), keys},
		{"the same key_id twice, one bad", feed, encodeSigs(t, wrongFeed, good), keys},

		// The list.
		{"an empty list", feed, encodeSigs(t), keys},
		{"nine signatures, refused unverified", feed, encodeSigs(t, nine...), keys},
		{"a list over 4 KiB", feed, padded, keys},
		{"no list", feed, nil, keys},
		{"a bare array", feed, []byte(`[{"key_id":"` + good.KeyID + `","signature":"` + good.Signature + `"}]`), keys},
		{"a null list", feed, []byte(`{"type":"conch-update-feed-signatures","version":1,"signatures":null}`), keys},
		{"another type", feed, bytes.Replace(encodeSigs(t, good), []byte(`"conch-update-feed-signatures"`), []byte(`"conch-update-feed"`), 1), keys},
		{"version 2", feed, bytes.Replace(encodeSigs(t, good), []byte(`"version":1`), []byte(`"version":2`), 1), keys},
		{"an unknown field", feed, bytes.Replace(encodeSigs(t, good), []byte(`"version":1`), []byte(`"version":1,"note":"x"`), 1), keys},
		{"an unknown entry field", feed, bytes.Replace(encodeSigs(t, good), []byte(`"key_id"`), []byte(`"alg":"ed25519","key_id"`), 1), keys},
		{"a duplicate entry field", feed, bytes.Replace(encodeSigs(t, good), []byte(`"key_id"`), []byte(`"key_id":"`+unknown.KeyID+`","key_id"`), 1), keys},
		{"a signature as a number", feed, []byte(`{"type":"conch-update-feed-signatures","version":1,"signatures":[{"key_id":"` + good.KeyID + `","signature":1}]}`), keys},
		{"trailing data", feed, append(encodeSigs(t, good), []byte(`{}`)...), keys},
	}
	for _, tc := range refused {
		t.Run("refuses/"+tc.name, func(t *testing.T) {
			if err := VerifyUpdateFeed(tc.feed, tc.sigs, tc.keys); err == nil {
				t.Fatal("refused signature list was accepted")
			}
		})
	}
}

// u is a well-formed signature by a key no test trusts, with a distinct
// key_id per n.
func u(t *testing.T, n int) UpdateFeedSignatureV1 {
	t.Helper()
	seed := sha256.Sum256([]byte("u" + strconv.Itoa(n)))
	return sign(t, []byte("unrelated"), ed25519.NewKeyFromSeed(seed[:]))
}

func flip(b []byte, i int) []byte {
	out := bytes.Clone(b)
	out[i] ^= 0x01
	return out
}

func TestUpdateKeyID(t *testing.T) {
	pub := ed25519.PublicKey(hexBytes(t, rfc8032Vectors[0].public))
	if got := UpdateKeyID(pub); got != hex.EncodeToString(sha256Of(pub)[:8]) || len(got) != 16 {
		t.Fatalf("UpdateKeyID = %s", got)
	}
	for _, bad := range []ed25519.PublicKey{nil, pub[:31], append(slices.Clone(pub), 0)} {
		if got := UpdateKeyID(bad); got != "" {
			t.Errorf("UpdateKeyID of a %d-byte key = %q, want \"\"", len(bad), got)
		}
	}
}

func TestSignUpdateFeed(t *testing.T) {
	feed := readUpdateFixture(t, "update-feed-v1.json")
	if _, err := SignUpdateFeed(feed, ed25519.PrivateKey(make([]byte, 31))); err == nil {
		t.Error("a short private key was accepted")
	}
	if _, err := SignUpdateFeed(nil, updateTestKey(t)); err == nil {
		t.Error("an empty feed was signed")
	}
	if _, err := SignUpdateFeed(make([]byte, UpdateFeedMaxBytes+1), updateTestKey(t)); err == nil {
		t.Error("a feed over the cap was signed")
	}
}

// A validly signed feed is only accepted for the component, channel and
// platform it was requested as: a beta feed or a Windows feed served at the
// alpha Linux path is refused, though its signature verifies.
func TestVerifyAndParseUpdateFeedV1(t *testing.T) {
	key := updateTestKey(t)
	keys := keySet(key)
	signed := func(t *testing.T, f UpdateFeedV1) ([]byte, []byte) {
		t.Helper()
		data, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return data, encodeSigs(t, sign(t, data, key))
	}
	windowsFeed := readUpdateFixture(t, "update-feed-v1.json")
	windowsSigs := readUpdateFixture(t, "update-feed-v1.json.sigs")
	linux, err := ParseUpdateFeedV1(readUpdateFixture(t, "update-feed-v1-linux.json"))
	if err != nil {
		t.Fatal(err)
	}
	linuxFeed, linuxSigs := signed(t, linux)
	beta := linux
	beta.Channel = UpdateChannelBeta
	beta.Releases = []UpdateFeedReleaseV1{linux.Releases[0]}
	beta.Releases[0].Tag, beta.Releases[0].AppVersion, beta.Releases[0].HelperVersion = "v0.2.0-beta.1", "0.2.0-beta.1", "0.2.0-beta.1"
	beta.Releases[0].DebianVersion = "0.2.0~beta.1"
	betaFeed, betaSigs := signed(t, beta)

	if got, err := VerifyAndParseUpdateFeedV1(linuxFeed, linuxSigs, keys, UpdateChannelAlpha, UpdatePlatformLinuxX64); err != nil || got.Platform != UpdatePlatformLinuxX64 {
		t.Fatalf("the alpha Linux feed for alpha Linux: %v", err)
	}
	if _, err := VerifyAndParseUpdateFeedV1(windowsFeed, windowsSigs, keys, UpdateChannelAlpha, UpdatePlatformWindowsX64); err != nil {
		t.Fatalf("the alpha Windows feed for alpha Windows: %v", err)
	}
	if _, err := VerifyAndParseUpdateFeedV1(betaFeed, betaSigs, keys, UpdateChannelBeta, UpdatePlatformLinuxX64); err != nil {
		t.Fatalf("the beta Linux feed for beta Linux: %v", err)
	}

	for _, tc := range []struct {
		name       string
		feed, sigs []byte
		channel    UpdateChannel
		platform   UpdatePlatform
	}{
		{"a beta feed served for alpha", betaFeed, betaSigs, UpdateChannelAlpha, UpdatePlatformLinuxX64},
		{"a Windows feed served for Linux", windowsFeed, windowsSigs, UpdateChannelAlpha, UpdatePlatformLinuxX64},
		{"a Linux feed served for Windows", linuxFeed, linuxSigs, UpdateChannelAlpha, UpdatePlatformWindowsX64},
		{"an alpha feed served for beta", linuxFeed, linuxSigs, UpdateChannelBeta, UpdatePlatformLinuxX64},
		{"an alpha feed served for macOS", linuxFeed, linuxSigs, UpdateChannelAlpha, UpdatePlatformMacOSArm64},
		{"an unknown requested channel", linuxFeed, linuxSigs, "nightly", UpdatePlatformLinuxX64},
		{"an unknown requested platform", linuxFeed, linuxSigs, UpdateChannelAlpha, "linux-arm64"},
		{"a signature from another feed", linuxFeed, windowsSigs, UpdateChannelAlpha, UpdatePlatformLinuxX64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyAndParseUpdateFeedV1(tc.feed, tc.sigs, keys, tc.channel, tc.platform); err == nil {
				t.Fatal("a feed for another channel or platform was accepted")
			}
		})
	}
	// The signature alone verifies: the refusal above is the binding, not
	// the signature.
	if err := VerifyUpdateFeed(betaFeed, betaSigs, keys); err != nil {
		t.Fatal(err)
	}
	// A signed feed that fails strict parsing is refused after verifying.
	bad := append(bytes.Clone(linuxFeed[:len(linuxFeed)-1]), []byte(`, "x": 1}`)...)
	if _, err := VerifyAndParseUpdateFeedV1(bad, encodeSigs(t, sign(t, bad, key)), keys, UpdateChannelAlpha, UpdatePlatformLinuxX64); err == nil {
		t.Fatal("a signed feed with an unknown field was accepted")
	}
}
