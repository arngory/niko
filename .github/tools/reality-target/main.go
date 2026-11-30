// reality-target: a TLS 1.3 server for interop jobs to stand behind REALITY as its target, a site's stand-in.
// It speaks Go's crypto/tls with its default groups (X25519MLKEM768 first, as Go fronts and most sites today), or
// X25519 alone with -classical, under a self-signed certificate for -name, and answers any request with 204. With
// -chain N the certificate is a leaf under N intermediates of RSA-4096, sent with them, as a site's chain: REALITY
// with ML-DSA-65 (mldsa65Seed) pads its own certificate, which carries the signature's 3309 bytes, to the length of
// the target's Certificate message and fails every handshake when it does not fit, as a lone self-signed one does.
//
//	reality-target -listen 127.0.0.1:14443 -name www.example.com [-classical] [-chain N]
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"flag"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:14443", "address to listen on")
	name := flag.String("name", "www.example.com", "the certificate's name")
	classical := flag.Bool("classical", false, "offer X25519 alone, as a site without X25519MLKEM768")
	chain := flag.Int("chain", 0, "intermediates of RSA-4096 above the leaf, sent with it")
	flag.Parse()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	notBefore, notAfter := time.Now().Add(-time.Hour), time.Now().Add(30*24*time.Hour)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: *name}, DNSNames: []string{*name},
		NotBefore: notBefore, NotAfter: notAfter,
	}
	// the leaf's issuer: the leaf itself, or the last of the intermediates, the first of them signed by a root that
	// is not sent; sent nearest the leaf first
	var issuers [][]byte
	parent, parentKey := template, any(key)
	if *chain > 0 {
		root, rootKey := newCA(0, nil, nil)
		parent, parentKey = root, rootKey
	}
	for i := 1; i <= *chain; i++ {
		ca, caKey := newCA(i, parent, parentKey)
		issuers = append([][]byte{ca.Raw}, issuers...)
		parent, parentKey = ca, caKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	if err != nil {
		log.Fatal(err)
	}
	config := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: append([][]byte{der}, issuers...), PrivateKey: key}},
		NextProtos:   []string{"h2", "http/1.1"},
	}
	if *classical {
		config.CurvePreferences = []tls.CurveID{tls.X25519}
	}
	server := &http.Server{
		Addr:      *listen,
		TLSConfig: config,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	size := 0
	for _, c := range config.Certificates[0].Certificate {
		size += len(c)
	}
	log.Printf("reality-target on %s for %s (classical %v, %d intermediates, %d bytes of certificates)", *listen,
		*name, *classical, *chain, size)
	log.Fatal(server.ListenAndServeTLS("", ""))
}

// newCA is a CA of RSA-4096 issued by parent (nil: by itself).
func newCA(n int, parent *x509.Certificate, parentKey any) (*x509.Certificate, *rsa.PrivateKey) {
	key, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		log.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(n + 2)), Subject: pkix.Name{CommonName: "reality-target CA " + strconv.Itoa(n)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	if parent == nil {
		parent, parentKey = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	if err != nil {
		log.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		log.Fatal(err)
	}
	return ca, key
}
