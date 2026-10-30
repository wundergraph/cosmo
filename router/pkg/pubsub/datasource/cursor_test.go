package datasource

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	streamsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/streams/v1"
	"google.golang.org/protobuf/proto"
)

// Test layout
//
// The codec is tested through its public contract (Issue / Verify) plus two
// "specification" tests that pin the wire format byte by byte, because a cursor
// issued by one router version must stay verifiable by another.
//
//	TestCursorCodec_Spec           wire layout, tag and client binding recomputed from primitives
//	TestCursorCodec_Verify         every way a cursor is accepted or rejected, one table
//	TestCursorCodec_ResumeWindow   age check
//	TestCursorCodec_Keyring        key selection, rotation, expiry, keyring validation
//	TestCursorCodec_ClientIdentity which identities share a binding and which must not
//	TestCursorCodec_PayloadSize    size backstop
//	TestCursor_MarshalUnmarshal    payload encoding

const (
	testKeyID = 5
)

func testSecret(b byte) []byte {
	return slices.Repeat([]byte{b}, cursorMinSecretSize)
}

func testCursor() *streamsv1.Cursor {
	return &streamsv1.Cursor{
		ProviderId: "my-kafka",
		Position: &streamsv1.Cursor_Kafka{
			Kafka: &streamsv1.KafkaCursorPosition{
				Topics: map[string]*streamsv1.KafkaPartitionPositions{
					"employees": {
						Partitions: map[int32]*streamsv1.KafkaPartitionOffset{
							0: {Epoch: 3, Offset: 42},
							1: {Epoch: -1, Offset: 7},
						},
					},
				},
			},
		},
	}
}

var (
	testRequestData = []byte("request-data")
	testIdentity    = ClientIdentity{Authenticated: true, Authenticator: "jwt", Issuer: "iss", Subject: "alice"}
)

func mustCodec(t *testing.T, window time.Duration, keys ...CursorKey) *CursorCodec {
	t.Helper()
	codec, err := NewCursorCodec(keys, window)
	require.NoError(t, err)
	return codec
}

func mustIssue(t *testing.T, codec *CursorCodec) string {
	t.Helper()
	wire, err := codec.Issue(testCursor(), testRequestData, testIdentity)
	require.NoError(t, err)
	return wire
}

func decodeWire(t *testing.T, wire string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(wire)
	require.NoError(t, err, "wire format must be unpadded url-safe base64")
	require.Greater(t, len(raw), cursorHeaderSize+cursorTagSize)
	return raw
}

func payloadOf(raw []byte) []byte { return raw[cursorHeaderSize : len(raw)-cursorTagSize] }

func keyIDOf(t *testing.T, wire string) uint8 { return decodeWire(t, wire)[1] }

// signRaw wraps an arbitrary payload in a correctly tagged wire format. It allows crafting
// cursors Issue() would never produce: old ones, incomplete ones, ones with an unknown version.
func signRaw(t *testing.T, codec *CursorCodec, keyID, version uint8, payload []byte) string {
	t.Helper()
	key, ok := codec.key(keyID)
	require.True(t, ok)

	wire := append([]byte{version, key.id}, payload...)
	wire = append(wire, cursorTag(key, version, payload, testRequestData)...)
	return base64.RawURLEncoding.EncodeToString(wire)
}

// signCursor signs a cursor bound to testIdentity. Fields the cursor already carries are kept.
func signCursor(t *testing.T, codec *CursorCodec, keyID uint8, cur *streamsv1.Cursor) string {
	t.Helper()
	key, ok := codec.key(keyID)
	require.True(t, ok)
	if cur.ClientBinding == nil {
		cur.ClientBinding = clientBinding(key, testIdentity)
	}
	payload, err := proto.Marshal(cur) // not MarshalCursor, which refuses incomplete cursors
	require.NoError(t, err)
	return signRaw(t, codec, keyID, cursorVersion, payload)
}

func requireDeliveryGuaranteeError(t *testing.T, err error, code string) {
	t.Helper()
	var dgErr *DeliveryGuaranteeError
	require.ErrorAs(t, err, &dgErr)
	assert.Equal(t, code, dgErr.Code)
}

// hmac16 is the specification of both the tag and the client binding:
// the first 16 bytes of HMAC-SHA256 keyed with HKDF-SHA256(secret, no salt, label, 32 bytes).
func hmac16(t *testing.T, secret []byte, label string, parts ...[]byte) []byte {
	t.Helper()
	k, err := hkdf.Key(sha256.New, secret, nil, label, sha256.Size)
	require.NoError(t, err)
	mac := hmac.New(sha256.New, k)
	for _, p := range parts {
		mac.Write(p)
	}
	return mac.Sum(nil)[:16]
}

func lp(s string) []byte { return append([]byte{byte(len(s))}, s...) }

// TestCursorCodec_Spec pins the wire format against an independent re-implementation.
// If this fails, cursors already handed out to clients stop verifying.
func TestCursorCodec_Spec(t *testing.T) {
	t.Parallel()

	secret := testSecret(7)
	codec := mustCodec(t, 0, CursorKey{ID: testKeyID, Secret: secret})

	t.Run("test wire format covers domain, header, payload and request data", func(t *testing.T) {
		t.Parallel()

		before := time.Now().UnixMilli()
		in := testCursor()
		in.IssuedAt = 1 // must be overwritten, and the input must stay untouched
		wire, err := codec.Issue(in, testRequestData, testIdentity)
		require.NoError(t, err)
		after := time.Now().UnixMilli()
		assert.Equal(t, int64(1), in.GetIssuedAt(), "the given cursor must not be modified")
		assert.Nil(t, in.GetClientBinding(), "the given cursor must not be modified")

		raw := decodeWire(t, wire)
		assert.Equal(t, cursorVersion, raw[0], "version")
		assert.Equal(t, byte(testKeyID), raw[1], "key id")

		cur := &streamsv1.Cursor{}
		require.NoError(t, proto.Unmarshal(payloadOf(raw), cur))
		assert.Equal(t, "my-kafka", cur.GetProviderId())
		assert.Equal(t, int64(42), cur.GetKafka().GetTopics()["employees"].GetPartitions()[0].GetOffset())
		assert.Equal(t, int32(-1), cur.GetKafka().GetTopics()["employees"].GetPartitions()[1].GetEpoch())
		assert.GreaterOrEqual(t, cur.GetIssuedAt(), before, "IssuedAt is the time of issuing")
		assert.LessOrEqual(t, cur.GetIssuedAt(), after, "IssuedAt is the time of issuing")

		// domain is not length-prefixed; payload and request data are.
		wantTag := hmac16(t, secret, "cosmo/cursor/tag/v1",
			[]byte("cosmo/cursor/v1"),
			[]byte{0x01, testKeyID},
			binary.AppendUvarint(nil, uint64(len(payloadOf(raw)))), payloadOf(raw),
			binary.AppendUvarint(nil, uint64(len(testRequestData))), testRequestData,
		)
		assert.Equal(t, wantTag, raw[len(raw)-cursorTagSize:])

		// and the binding inside the payload is the one of the client the cursor was issued to.
		wantBinding := hmac16(t, secret, "cosmo/cursor/client/v1",
			[]byte{0x01, 0x01}, lp("jwt"), lp("iss"), []byte{0}, lp("alice"))
		assert.Equal(t, wantBinding, cur.GetClientBinding())
	})

	t.Run("client binding", func(t *testing.T) {
		t.Parallel()

		for name, tc := range map[string]struct {
			id        ClientIdentity
			canonical []byte
		}{
			"anonymous client hashes only version and kind byte": {ClientIdentity{}, []byte{0x01, 0x00}},
			"anonymous client ignores any claim":                 {ClientIdentity{Authenticator: "jwt", Issuer: "iss", Subject: "alice"}, []byte{0x01, 0x00}},
			"authenticated, no claims":                           {ClientIdentity{Authenticated: true}, []byte{0x01, 0x01, 0, 0, 0, 0}},
			"authenticated, audiences are sorted": {
				ClientIdentity{Authenticated: true, Authenticator: "jwt", Issuer: "iss", Audience: []string{"aud-b", "aud-a"}, Subject: "alice"},
				slices.Concat([]byte{0x01, 0x01}, lp("jwt"), lp("iss"), []byte{2}, lp("aud-a"), lp("aud-b"), lp("alice")),
			},
		} {
			wire, err := codec.Issue(testCursor(), testRequestData, tc.id)
			require.NoError(t, err, name)
			cur := &streamsv1.Cursor{}
			require.NoError(t, proto.Unmarshal(payloadOf(decodeWire(t, wire)), cur), name)

			assert.Equal(t, hmac16(t, secret, "cosmo/cursor/client/v1", tc.canonical), cur.GetClientBinding(), name)
		}
	})
}

// TestCursorCodec_Verify is the whole accept / reject matrix of a single cursor.
// Every row starts from a valid cursor and changes exactly one thing, so a row can only
// be rejected for the reason it names. The first row is the control that proves it.
func TestCursorCodec_Verify(t *testing.T) {
	t.Parallel()

	key1 := CursorKey{ID: 1, Secret: testSecret(1)}
	key2 := CursorKey{ID: 2, Secret: testSecret(2)}
	codec := mustCodec(t, 0, key1)

	type input struct {
		wire        string
		requestData []byte
		identity    ClientIdentity
		codec       *CursorCodec
	}
	valid := func(t *testing.T) input {
		return input{mustIssue(t, codec), testRequestData, testIdentity, codec}
	}
	validPayload := func(t *testing.T) []byte {
		cur := testCursor()
		cur.ClientBinding = clientBinding(codec.keys[0], testIdentity)
		payload, err := MarshalCursor(cur)
		require.NoError(t, err)
		return payload
	}
	reencode := func(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

	tests := []struct {
		name string
		// mutate turns the valid input into the one under test.
		mutate func(t *testing.T, in *input)
		// wantCode is empty when the cursor must be accepted.
		wantCode string
	}{
		{name: "valid cursor (control)", mutate: func(t *testing.T, in *input) {}},

		// Integrity: nothing but the exact bytes Issue() produced is accepted.
		{
			name: "different request data",
			mutate: func(t *testing.T, in *input) {
				in.requestData = []byte("other")
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{name: "empty string", mutate: func(t *testing.T, in *input) { in.wire = "" }, wantCode: DeliveryGuaranteeErrorCodeCursorInvalid},
		{name: "not base64", mutate: func(t *testing.T, in *input) { in.wire = "!!!" }, wantCode: DeliveryGuaranteeErrorCodeCursorInvalid},
		{name: "padded base64", mutate: func(t *testing.T, in *input) { in.wire += "=" }, wantCode: DeliveryGuaranteeErrorCodeCursorInvalid},
		{
			name: "shorter than header and tag",
			mutate: func(t *testing.T, in *input) {
				in.wire = reencode(decodeWire(t, in.wire)[:cursorHeaderSize+cursorTagSize-1])
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name: "truncated by one byte",
			mutate: func(t *testing.T, in *input) {
				raw := decodeWire(t, in.wire)
				in.wire = reencode(raw[:len(raw)-1])
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},

		// Authenticity: the key that is configured under the id decides.
		{
			name:     "key was removed from the keyring",
			mutate:   func(t *testing.T, in *input) { in.codec = mustCodec(t, 0, key2) },
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name: "same key id, different secret",
			mutate: func(t *testing.T, in *input) {
				in.codec = mustCodec(t, 0, CursorKey{ID: 1, Secret: testSecret(9)})
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name:   "issued by a key that has since been rotated out of signing",
			mutate: func(t *testing.T, in *input) { in.codec = mustCodec(t, 0, key1, key2) },
		},

		// Versioning: the tag is valid for these, so only the version check can reject them.
		{
			name:   "known version, validly tagged (control for the rows below)",
			mutate: func(t *testing.T, in *input) { in.wire = signRaw(t, codec, 1, 0x01, validPayload(t)) },
		},
		{
			name:     "unknown version 0x00, validly tagged",
			mutate:   func(t *testing.T, in *input) { in.wire = signRaw(t, codec, 1, 0x00, validPayload(t)) },
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name:     "unknown version 0x02, validly tagged",
			mutate:   func(t *testing.T, in *input) { in.wire = signRaw(t, codec, 1, 0x02, validPayload(t)) },
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},

		// Genuinely signed by us, but not a usable cursor, e.g. a position of a provider type this router does not know.
		{
			name: "signed payload without position",
			mutate: func(t *testing.T, in *input) {
				in.wire = signCursor(t, codec, 1, &streamsv1.Cursor{ClientBinding: clientBinding(codec.keys[0], testIdentity)})
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name: "signed payload with a short client binding",
			mutate: func(t *testing.T, in *input) {
				cur := testCursor()
				cur.ClientBinding = clientBinding(codec.keys[0], testIdentity)[:8]
				in.wire = signCursor(t, codec, 1, cur)
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},
		{
			name: "signed payload that is not protobuf",
			mutate: func(t *testing.T, in *input) {
				in.wire = signRaw(t, codec, 1, 0x01, []byte{0xff, 0xff, 0xff, 0xff, 0xff})
			},
			wantCode: DeliveryGuaranteeErrorCodeCursorInvalid,
		},

		// Binding: a genuine cursor of another client. Distinct from Invalid so callers can tell.
		{
			name:     "different subject",
			mutate:   func(t *testing.T, in *input) { in.identity.Subject = "bob" },
			wantCode: DeliveryGuaranteeErrorCodeCursorClientMismatch,
		},
		{
			name:     "anonymous client presents an authenticated cursor",
			mutate:   func(t *testing.T, in *input) { in.identity = ClientIdentity{} },
			wantCode: DeliveryGuaranteeErrorCodeCursorClientMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := valid(t)
			tc.mutate(t, &in)

			cur, err := in.codec.Verify(in.wire, in.requestData, in.identity)
			if tc.wantCode == "" {
				require.NoError(t, err)
				assert.Equal(t, "my-kafka", cur.GetProviderId())
				return
			}
			assert.Nil(t, cur)
			requireDeliveryGuaranteeError(t, err, tc.wantCode)
		})
	}

	t.Run("flipping any single bit of the wire format is rejected", func(t *testing.T) {
		t.Parallel()
		raw := decodeWire(t, mustIssue(t, codec))

		for i := range raw {
			tampered := slices.Clone(raw)
			tampered[i] ^= 0x01
			_, err := codec.Verify(reencode(tampered), testRequestData, testIdentity)
			requireDeliveryGuaranteeError(t, err, DeliveryGuaranteeErrorCodeCursorInvalid)
		}
	})
}

func TestCursorCodec_ResumeWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		window   time.Duration
		age      time.Duration
		wantCode string
	}{
		{"within the window", time.Hour, time.Minute, ""},
		{"older than the window", time.Hour, 2 * time.Hour, DeliveryGuaranteeErrorCodeCursorExpired},
		{"no window never expires", 0, 10 * 365 * 24 * time.Hour, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			codec := mustCodec(t, tc.window, CursorKey{ID: 1, Secret: testSecret(1)})

			cur := testCursor()
			cur.IssuedAt = time.Now().Add(-tc.age).UnixMilli()
			_, err := codec.Verify(signCursor(t, codec, 1, cur), testRequestData, testIdentity)

			if tc.wantCode == "" {
				require.NoError(t, err)
				return
			}
			requireDeliveryGuaranteeError(t, err, tc.wantCode)
		})
	}
}

func TestCursorCodec_Keyring(t *testing.T) {
	t.Parallel()

	key1 := CursorKey{ID: 1, Secret: testSecret(1)}
	key2 := CursorKey{ID: 2, Secret: testSecret(2)}
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)

	t.Run("signs with the highest key that has not expired, regardless of config order", func(t *testing.T) {
		t.Parallel()
		with := func(k CursorKey, exp time.Time) CursorKey { k.ExpiresAt = exp; return k }

		for name, tc := range map[string]struct {
			keys []CursorKey
			want uint8
		}{
			"ascending":                     {[]CursorKey{key1, key2}, 2},
			"descending":                    {[]CursorKey{key2, key1}, 2},
			"highest expires in the future": {[]CursorKey{key1, with(key2, future)}, 2},
			"highest is expired":            {[]CursorKey{key1, with(key2, past)}, 1},
		} {
			assert.Equal(t, tc.want, keyIDOf(t, mustIssue(t, mustCodec(t, 0, tc.keys...))), name)
		}
	})

	t.Run("an expired key stops signing but keeps verifying", func(t *testing.T) {
		t.Parallel()
		wire := mustIssue(t, mustCodec(t, 0, key1, key2))
		require.Equal(t, uint8(2), keyIDOf(t, wire))

		expired := key2
		expired.ExpiresAt = past
		_, err := mustCodec(t, 0, key1, expired).Verify(wire, testRequestData, testIdentity)
		require.NoError(t, err)
	})

	t.Run("fails to issue when every key is expired", func(t *testing.T) {
		t.Parallel()
		a, b := key1, key2
		a.ExpiresAt, b.ExpiresAt = past, past
		_, err := mustCodec(t, 0, a, b).Issue(testCursor(), testRequestData, testIdentity)
		assert.Error(t, err)
	})

	t.Run("invalid keyrings are rejected", func(t *testing.T) {
		t.Parallel()
		for name, keys := range map[string][]CursorKey{
			"empty":        nil,
			"short secret": {{ID: 1, Secret: make([]byte, cursorMinSecretSize-1)}},
			"duplicate id": {key1, {ID: 1, Secret: key2.Secret}},
		} {
			_, err := NewCursorCodec(keys, 0)
			assert.Error(t, err, name)
		}
	})
}

type testCursorSubscriptionConfig struct {
	providerType ProviderType
	providerID   string
	topics       []string
}

func (c testCursorSubscriptionConfig) ProviderID() string         { return c.providerID }
func (c testCursorSubscriptionConfig) ProviderType() ProviderType { return c.providerType }
func (c testCursorSubscriptionConfig) RootFieldName() string      { return "field" }
func (c testCursorSubscriptionConfig) CursorTopics() []string     { return c.topics }
func (c testCursorSubscriptionConfig) DeliveryGuaranteeMode() DeliveryGuaranteeMode {
	return ""
}

func TestCursorRequestData(t *testing.T) {
	t.Parallel()

	// expected is the specification: uvarint-length-prefixed provider type and provider id,
	// uvarint topic count, then every topic length-prefixed in sorted order.
	lp := func(s string) []byte { return append([]byte{byte(len(s))}, s...) }
	join := func(parts ...[]byte) []byte { return slices.Concat(parts...) }

	t.Run("follows the specification", func(t *testing.T) {
		t.Parallel()
		got, err := cursorRequestData(testCursorSubscriptionConfig{
			providerType: "kafka", providerID: "my-kafka", topics: []string{"b", "a"},
		})
		require.NoError(t, err)
		assert.Equal(t, join(lp("kafka"), lp("my-kafka"), []byte{2}, lp("a"), lp("b")), got)
	})

	t.Run("topic order does not matter and the config is not modified", func(t *testing.T) {
		t.Parallel()
		topics := []string{"b", "a", "c"}
		a, err := cursorRequestData(testCursorSubscriptionConfig{providerType: "kafka", providerID: "p", topics: topics})
		require.NoError(t, err)
		b, err := cursorRequestData(testCursorSubscriptionConfig{providerType: "kafka", providerID: "p", topics: []string{"c", "b", "a"}})
		require.NoError(t, err)
		assert.Equal(t, a, b)
		assert.Equal(t, []string{"b", "a", "c"}, topics)
	})

	t.Run("differs per subscription", func(t *testing.T) {
		t.Parallel()
		base := testCursorSubscriptionConfig{providerType: "kafka", providerID: "p", topics: []string{"a", "b"}}
		baseData, err := cursorRequestData(base)
		require.NoError(t, err)

		for name, conf := range map[string]testCursorSubscriptionConfig{
			"provider type":    {providerType: "nats", providerID: "p", topics: []string{"a", "b"}},
			"provider id":      {providerType: "kafka", providerID: "q", topics: []string{"a", "b"}},
			"extra topic":      {providerType: "kafka", providerID: "p", topics: []string{"a", "b", "c"}},
			"fewer topics":     {providerType: "kafka", providerID: "p", topics: []string{"a"}},
			"different topic":  {providerType: "kafka", providerID: "p", topics: []string{"a", "c"}},
			"topics merged":    {providerType: "kafka", providerID: "p", topics: []string{"ab"}},
			"no topics":        {providerType: "kafka", providerID: "p"},
			"id moved to type": {providerType: "kafkap", providerID: "", topics: []string{"a", "b"}},
		} {
			data, err := cursorRequestData(conf)
			require.NoError(t, err, name)
			assert.NotEqual(t, baseData, data, name)
		}
	})

	t.Run("topic boundaries are unambiguous", func(t *testing.T) {
		t.Parallel()
		a, err := cursorRequestData(testCursorSubscriptionConfig{providerType: "kafka", providerID: "p", topics: []string{"a", "bc"}})
		require.NoError(t, err)
		b, err := cursorRequestData(testCursorSubscriptionConfig{providerType: "kafka", providerID: "p", topics: []string{"ab", "c"}})
		require.NoError(t, err)
		assert.NotEqual(t, a, b)
	})

	t.Run("provider without cursor support is rejected", func(t *testing.T) {
		t.Parallel()
		_, err := cursorRequestData(subscriptionConfigWithoutCursors{})
		assert.Error(t, err)
	})
}

// subscriptionConfigWithoutCursors implements SubscriptionEventConfiguration only.
type subscriptionConfigWithoutCursors struct{}

func (subscriptionConfigWithoutCursors) ProviderID() string         { return "p" }
func (subscriptionConfigWithoutCursors) ProviderType() ProviderType { return "other" }
func (subscriptionConfigWithoutCursors) RootFieldName() string      { return "field" }
func (subscriptionConfigWithoutCursors) DeliveryGuaranteeMode() DeliveryGuaranteeMode {
	return ""
}

// TestCursorCodec_ClientIdentity covers the security property of the binding:
// different identities must never collide, equivalent ones must match.
func TestCursorCodec_ClientIdentity(t *testing.T) {
	t.Parallel()

	codec := mustCodec(t, 0, CursorKey{ID: 1, Secret: testSecret(1)})
	binding := func(id ClientIdentity) []byte { return clientBinding(codec.keys[0], id) }

	auth := func(mod func(*ClientIdentity)) ClientIdentity {
		id := ClientIdentity{Authenticated: true}
		mod(&id)
		return id
	}

	t.Run("distinct identities do not share a binding", func(t *testing.T) {
		t.Parallel()
		identities := map[string]ClientIdentity{
			"anonymous":                         {},
			"authenticated, no claims":          {Authenticated: true},
			"authenticator auth + subject 0123": auth(func(i *ClientIdentity) { i.Authenticator, i.Subject = "auth", "0123" }),
			"authenticator auth0 + subject 123": auth(func(i *ClientIdentity) { i.Authenticator, i.Subject = "auth0", "123" }),
			"audiences a, bc":                   auth(func(i *ClientIdentity) { i.Audience = []string{"a", "bc"} }),
			"audiences ab, c":                   auth(func(i *ClientIdentity) { i.Audience = []string{"ab", "c"} }),
			"issuer x":                          auth(func(i *ClientIdentity) { i.Issuer = "x" }),
			"authenticator x":                   auth(func(i *ClientIdentity) { i.Authenticator = "x" }),
			"subject x":                         auth(func(i *ClientIdentity) { i.Subject = "x" }),
		}

		seen := map[string]string{}
		for name, id := range identities {
			b := string(binding(id))
			if other, dup := seen[b]; dup {
				t.Errorf("%q and %q share a client binding", name, other)
			}
			seen[b] = name
		}
	})

	t.Run("equivalent identities share a binding", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t,
			binding(ClientIdentity{Authenticated: true, Audience: []string{"x", "y"}}),
			binding(ClientIdentity{Authenticated: true, Audience: []string{"y", "x"}}),
			"audience order")
		assert.Equal(t,
			binding(ClientIdentity{}),
			binding(ClientIdentity{Authenticator: "jwt", Issuer: "iss", Subject: "alice"}),
			"claims of an anonymous client")
	})
}

func TestCursorCodec_PayloadSize(t *testing.T) {
	t.Parallel()

	withPartitions := func(n int) *streamsv1.Cursor {
		partitions := make(map[int32]*streamsv1.KafkaPartitionOffset, n)
		for i := range n {
			partitions[int32(i)] = &streamsv1.KafkaPartitionOffset{Epoch: 3, Offset: 1 << 40}
		}
		cur := testCursor()
		cur.Position = &streamsv1.Cursor_Kafka{Kafka: &streamsv1.KafkaCursorPosition{
			Topics: map[string]*streamsv1.KafkaPartitionPositions{"employees": {Partitions: partitions}},
		}}
		return cur
	}
	codec := mustCodec(t, 0, CursorKey{ID: 1, Secret: testSecret(1)})

	// 800 partitions is the realistic upper end the limit is sized for.
	wire, err := codec.Issue(withPartitions(800), testRequestData, testIdentity)
	require.NoError(t, err)
	_, err = codec.Verify(wire, testRequestData, testIdentity)
	require.NoError(t, err)

	wire, err = codec.Issue(withPartitions(5000), testRequestData, testIdentity)
	require.ErrorIs(t, err, errCursorTooLarge)
	assert.Empty(t, wire)
}

func TestCursor_MarshalUnmarshal(t *testing.T) {
	t.Parallel()

	binding := make([]byte, cursorClientBindingSize)
	kafkaPosition := &streamsv1.Cursor_Kafka{Kafka: &streamsv1.KafkaCursorPosition{}}

	t.Run("round trip is lossless and deterministic", func(t *testing.T) {
		t.Parallel()
		in := testCursor()
		in.IssuedAt = 123
		in.ClientBinding = binding

		first, err := MarshalCursor(in)
		require.NoError(t, err)
		for range 20 { // map iteration order is random, the bytes must not be
			again, err := MarshalCursor(in)
			require.NoError(t, err)
			require.Equal(t, first, again)
		}

		out, err := UnmarshalCursor(first)
		require.NoError(t, err)
		assert.True(t, proto.Equal(in, out))
	})

	t.Run("marshal rejects incomplete cursors", func(t *testing.T) {
		t.Parallel()
		_, err := MarshalCursor(&streamsv1.Cursor{ClientBinding: binding})
		assert.ErrorIs(t, err, errCursorPositionMissing)

		_, err = MarshalCursor(&streamsv1.Cursor{Position: kafkaPosition, ClientBinding: []byte{1, 2, 3}})
		assert.ErrorIs(t, err, errCursorClientBindingMissing)
	})

	t.Run("unmarshal rejects", func(t *testing.T) {
		t.Parallel()
		must := func(c *streamsv1.Cursor) []byte {
			data, err := proto.Marshal(c)
			require.NoError(t, err)
			return data
		}

		for name, tc := range map[string]struct {
			data []byte
			want error // nil: any error
		}{
			"garbage":                {[]byte{0xff, 0xff, 0xff, 0xff, 0xff}, nil},
			"empty":                  {nil, errCursorPositionMissing},
			"missing position":       {must(&streamsv1.Cursor{ProviderId: "p", ClientBinding: binding}), errCursorPositionMissing},
			"binding too short (0)":  {must(&streamsv1.Cursor{Position: kafkaPosition}), errCursorClientBindingMissing},
			"binding too short (15)": {must(&streamsv1.Cursor{Position: kafkaPosition, ClientBinding: make([]byte, 15)}), errCursorClientBindingMissing},
			"binding too long (17)":  {must(&streamsv1.Cursor{Position: kafkaPosition, ClientBinding: make([]byte, 17)}), errCursorClientBindingMissing},
		} {
			_, err := UnmarshalCursor(tc.data)
			if tc.want == nil {
				assert.Error(t, err, name)
			} else {
				assert.ErrorIs(t, err, tc.want, name)
			}
		}
	})
}
