package nikoresolvers

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"libcore/gittags"
	"libcore/gittags/gittagstest"
	"libcore/minisign"
	"libcore/nikosig"
	"libcore/nikosig/nikosigtest"
)

var (
	ml0, ml1 = nikosigtest.Derive("nikoresolvers epoch 0"), nikosigtest.Derive("nikoresolvers second signer")
	// epoch 0 with two signers, each with a pair of its own
	hybridKeys = Keys{0: {
		{Minisign: key0.pub, MLDSA: []nikosig.PublicKey{ml0.Pub}},
		{Minisign: key1.pub, MLDSA: []nikosig.PublicKey{ml1.Pub}},
	}}
)

func TestVerifyBothSignatures(t *testing.T) {
	epoch0(t)
	f := release(key0, 0, 12, goodList())
	comment := TrustedCommentPrefix + f.tag
	good := ml0.Sign(f.manifest, comment)
	flipped := bytes.Clone(good)
	flipped[len(flipped)-100] ^= 1
	second := release(key1, 0, 12, goodList()) // the same manifest, the second signer's minisig
	required := Keys{0: {{Minisign: key0.pub, MLDSA: []nikosig.PublicKey{ml0.Pub}, Required: true}}}
	for name, c := range map[string]struct {
		keys             Keys
		signature, mldsa []byte
		keyID            string // of the ML-DSA-65 file that held
		want             error
	}{
		"both hold":                            {hybridKeys, f.signature, good, ml0.Pub.KeyID(), nil},
		"the second signer's pair":             {hybridKeys, second.signature, ml1.Sign(f.manifest, comment), ml1.Pub.KeyID(), nil},
		"no file":                              {hybridKeys, f.signature, nil, "", nil},
		"no key pinned, the file is not read":  {testKeys, f.signature, []byte("anything"), "", nil},
		"the file of another manifest":         {hybridKeys, f.signature, ml0.Sign([]byte("{}"), comment), "", nikosig.ErrSignature},
		"a changed file":                       {hybridKeys, f.signature, flipped, "", ErrSignature},
		"an empty file":                        {hybridKeys, f.signature, []byte{}, "", nikosig.ErrFormat},
		"another comment in it":                {hybridKeys, f.signature, ml0.Sign(f.manifest, TrustedCommentPrefix+"r0.13"), "", nikosig.ErrTrustedComment},
		"a key that is not pinned":             {hybridKeys, f.signature, nikosigtest.Derive("x").Sign(f.manifest, comment), "", nikosig.ErrUnknownKey},
		"one signer's minisig, another's file": {hybridKeys, f.signature, ml1.Sign(f.manifest, comment), "", ErrSignature},
		"the legacy form beside a good file":   {hybridKeys, key0.signature("Ed", f.manifest, comment), good, "", minisign.ErrLegacy},
		"another tag's comment in both": {hybridKeys, key0.signature("ED", f.manifest, TrustedCommentPrefix+"r0.13"),
			ml0.Sign(f.manifest, TrustedCommentPrefix+"r0.13"), "", ErrTrustedComment},
		"required and there":     {required, f.signature, good, ml0.Pub.KeyID(), nil},
		"required and not there": {required, f.signature, nil, "", nikosig.ErrRequired},
	} {
		r, err := Verify(c.keys, f.tag, f.manifest, c.signature, c.mldsa, f.resolvers)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if err != nil {
			if !refused(err) {
				t.Errorf("%s: %v is not a refusal of the tag", name, err)
			}
			continue
		}
		if r.MLDSAKeyID != c.keyID || (c.keyID == "") != (r.MLDSA == nil) || c.keyID != "" && !bytes.Equal(r.MLDSA, c.mldsa) {
			t.Errorf("%s: key %q, %d bytes kept", name, r.MLDSAKeyID, len(r.MLDSA))
		}
	}
	// with two signers the refusal named is the signer's own, not that the other did not sign
	if _, err := Verify(hybridKeys, f.tag, f.manifest, second.signature, ml1.Sign([]byte("{}"), comment), f.resolvers); !errors.Is(err, nikosig.ErrSignature) {
		t.Errorf("the second signer's file, wrong: %v", err)
	}
}

func TestCheckAsksForThePair(t *testing.T) {
	epoch0(t)
	put := func(s *gittagstest.Server, version uint64, mldsa []byte) {
		f := release(key0, 0, version, goodList())
		publish(s, key0, f)
		if mldsa == nil {
			mldsa = ml0.Sign(f.manifest, TrustedCommentPrefix+f.tag)
		}
		s.Put(commitOf(0, version), MLDSASignatureName(ml0.Pub), mldsa)
	}
	asked := func(s *gittagstest.Server) (n int) {
		for _, path := range s.RawRequests() {
			if strings.HasSuffix(path, nikosig.Extension) {
				n++
			}
		}
		return n
	}
	s := gittagstest.New(t)
	put(s, 1, nil)
	out, err := checker(s, hybridKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.MLDSAKeyID != ml0.Pub.KeyID() || len(out.Alarms) != 0 || asked(s) != 1 {
		t.Fatalf("%+v %v, %d asked", out, err, asked(s))
	}

	// a key that is not pinned: the file is not asked for, however wrong it is
	s = gittagstest.New(t)
	put(s, 1, []byte("wrong"))
	if out, err = checker(s, testKeys).Check(context.Background(), Held{}); err != nil || out.Release == nil || out.Release.MLDSA != nil || asked(s) != 0 {
		t.Fatalf("%+v %v, %d asked", out, err, asked(s))
	}

	// a release with the minisign signature alone: a 404, and it is taken
	s = gittagstest.New(t)
	publish(s, key0, release(key0, 0, 1, goodList()))
	if out, err = checker(s, hybridKeys).Check(context.Background(), Held{}); err != nil || out.Release == nil || out.Release.MLDSA != nil || asked(s) != 1 {
		t.Fatalf("%+v %v, %d asked", out, err, asked(s))
	}

	// a wrong, an empty or an oversized file refuses its tag, and the one below is taken
	for name, bad := range map[string][]byte{
		"another manifest's": ml0.Sign([]byte("{}"), TrustedCommentPrefix+"r0.2"),
		"empty":              {},
		"over the limit":     bytes.Repeat([]byte("a"), nikosig.MaxFileSize+1),
	} {
		s = gittagstest.New(t)
		put(s, 1, nil)
		put(s, 2, bad)
		out, err = checker(s, hybridKeys).Check(context.Background(), Held{})
		if err != nil || out.Release == nil || out.Release.Tag != "r0.1" || len(out.Alarms) != 1 || !strings.HasPrefix(out.Alarms[0], "r0.2: ") {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
}

// failing answers a status for the .mldsa65 files and passes the rest on
type failing struct {
	http.RoundTripper
	status int
}

func (f failing) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, nikosig.Extension) {
		return f.RoundTripper.RoundTrip(r)
	}
	return &http.Response{StatusCode: f.status, Status: http.StatusText(f.status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

// Only a 404 is "no such file": any other answer never leaves the minisign signature alone to hold.
func TestAFailureIsNotAMissingFile(t *testing.T) {
	epoch0(t)
	for status, completed := range map[int]bool{403: false, 429: false, 500: false, 503: false, 410: true, 451: true} {
		s := gittagstest.New(t)
		publish(s, key0, release(key0, 0, 1, goodList()))
		c := checker(s, hybridKeys)
		transport := c.Client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		c.Client = &http.Client{Transport: failing{transport, status}}
		out, err := c.Check(context.Background(), Held{})
		if out.Release != nil {
			t.Errorf("%d: taken on the minisign signature alone", status)
		}
		// the tag's own answers are an alarm; GitHub's limits and 5xx are a check that did not complete
		if completed != (err == nil) || completed && len(out.Alarms) != 1 {
			t.Errorf("%d: %+v %v", status, out, err)
		}
		if !completed && !errors.Is(err, gittags.ErrLimited) && !errors.Is(err, gittags.ErrUnavailable) {
			t.Errorf("%d: %v", status, err)
		}
	}
}
