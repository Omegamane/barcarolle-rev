package apkpatch

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

const (
	v2BlockID         = 0x7109871A
	sigRSAPKCS1SHA256 = 0x0103
	apkSigMagic       = "APK Sig Block 42"
	createdBy         = "barcarolle-rev patch_client"
)

// Key is the throwaway signing key (key.pem: PKCS#8, cert.pem: self-signed X.509), the same files
// tools/patch_client.py makes with openssl. Keep it: Android only upgrades an app signed with the same key.
type Key struct {
	priv *rsa.PrivateKey
	cert *x509.Certificate
}

// LoadOrCreateKey reads dir/key.pem and dir/cert.pem, creating them on first use.
func LoadOrCreateKey(dir string) (*Key, bool, error) {
	kp, cp := filepath.Join(dir, "key.pem"), filepath.Join(dir, "cert.pem")
	kb, err1 := os.ReadFile(kp)
	cb, err2 := os.ReadFile(cp)
	if err1 != nil || err2 != nil {
		if !os.IsNotExist(err1) && err1 != nil {
			return nil, false, err1
		}
		k, err := createKey(kp, cp)
		return k, true, err
	}
	kblk, _ := pem.Decode(kb)
	cblk, _ := pem.Decode(cb)
	if kblk == nil || cblk == nil {
		return nil, false, errf("%s: not PEM", dir)
	}
	var priv *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(kblk.Bytes); err == nil {
		r, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, false, errf("%s: not an RSA key", kp)
		}
		priv = r
	} else if r, err := x509.ParsePKCS1PrivateKey(kblk.Bytes); err == nil {
		priv = r
	} else {
		return nil, false, errf("%s: %v", kp, err)
	}
	cert, err := x509.ParseCertificate(cblk.Bytes)
	if err != nil {
		return nil, false, errf("%s: %v", cp, err)
	}
	return &Key{priv, cert}, false, nil
}

func createKey(kp, cp string) (*Key, error) {
	if err := os.MkdirAll(filepath.Dir(kp), 0o755); err != nil {
		return nil, err
	}
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 159))
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "barcarolle-rev debug key"},
		NotBefore:    now,
		NotAfter:     now.AddDate(30, 0, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, err
	}
	cert, _ := x509.ParseCertificate(der)
	p8, _ := x509.MarshalPKCS8PrivateKey(priv)
	if err := os.WriteFile(kp, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p8}), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(cp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, err
	}
	return &Key{priv, cert}, nil
}

func (k *Key) sign(msg []byte) []byte {
	h := sha256.Sum256(msg)
	s, err := rsa.SignPKCS1v15(nil, k.priv, crypto.SHA256, h[:])
	if err != nil {
		panic(err)
	}
	return s
}

// ---------------------------------------------------------------------------- v1 (JAR signing)

// mfLine wraps a manifest line at 72 bytes; continuation lines start with one space.
func mfLine(s string) []byte {
	b := []byte(s)
	var out [][]byte
	first := true
	for len(b) > 0 {
		n := 71
		if first {
			n = 72
		}
		if len(b) > n {
			for n > 0 && b[n]&0xC0 == 0x80 { // don't split a UTF-8 sequence
				n--
			}
		} else {
			n = len(b)
		}
		line := b[:n]
		if !first {
			line = append([]byte{' '}, line...)
		}
		out = append(out, line)
		b, first = b[n:], false
	}
	return append(bytes.Join(out, []byte("\r\n")), "\r\n"...)
}

func b64sha256(b []byte) string {
	h := sha256.Sum256(b)
	return base64.StdEncoding.EncodeToString(h[:])
}

// v1Files builds META-INF/MANIFEST.MF, CERT.SF and CERT.RSA (SHA-256, PKCS#7 detached, no signed attributes:
// the same bytes as `openssl cms -sign -binary -noattr -md sha256`).
func v1Files(entries []*entry, k *Key) (mf, sf, rsaBlob []byte) {
	mf, sf = v1Text(entries)
	return mf, sf, pkcs7Detached(k, sf)
}

func v1Text(entries []*entry) (mf, sf []byte) {
	var names, digests []string
	for _, e := range entries {
		if len(e.name) > 0 && e.name[len(e.name)-1] == '/' {
			continue
		}
		names, digests = append(names, e.name), append(digests, b64sha256(e.data))
	}
	return v1TextDigests(names, digests)
}

// v1TextDigests is v1Text from each entry's name and base64 SHA-256 (for data apps, hashed while written).
func v1TextDigests(names, digests []string) (mf, sf []byte) {
	head := []byte("Manifest-Version: 1.0\r\nCreated-By: " + createdBy + "\r\n\r\n")
	type section struct {
		name string
		sec  []byte
	}
	var secs []section
	mf = append(mf, head...)
	for i, name := range names {
		sec := append(mfLine("Name: "+name), mfLine("SHA-256-Digest: "+digests[i])...)
		sec = append(sec, "\r\n"...)
		secs = append(secs, section{name, sec})
		mf = append(mf, sec...)
	}
	sf = []byte("Signature-Version: 1.0\r\nCreated-By: " + createdBy + "\r\n")
	sf = append(sf, mfLine("SHA-256-Digest-Manifest: "+b64sha256(mf))...)
	sf = append(sf, mfLine("SHA-256-Digest-Manifest-Main-Attributes: "+b64sha256(head))...)
	sf = append(sf, "X-Android-APK-Signed: 2\r\n\r\n"...)
	for _, s := range secs {
		sf = append(sf, mfLine("Name: "+s.name)...)
		sf = append(sf, mfLine("SHA-256-Digest: "+b64sha256(s.sec))...)
		sf = append(sf, "\r\n"...)
	}
	return mf, sf
}

// Minimal DER writer.
func tlv(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	n := len(body)
	var l []byte
	switch {
	case n < 0x80:
		l = []byte{byte(n)}
	case n < 0x100:
		l = []byte{0x81, byte(n)}
	case n < 0x10000:
		l = []byte{0x82, byte(n >> 8), byte(n)}
	default:
		l = []byte{0x83, byte(n >> 16), byte(n >> 8), byte(n)}
	}
	return append(append([]byte{tag}, l...), body...)
}

func oid(o asn1.ObjectIdentifier) []byte { b, _ := asn1.Marshal(o); return b }

var (
	oidSignedData = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidData       = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}
	oidSHA256     = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidRSA        = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
)

func pkcs7Detached(k *Key, content []byte) []byte {
	serial, _ := asn1.Marshal(k.cert.SerialNumber)
	sha := tlv(0x30, oid(oidSHA256))
	signer := tlv(0x30,
		[]byte{0x02, 0x01, 0x01},
		tlv(0x30, k.cert.RawIssuer, serial),
		sha,
		tlv(0x30, oid(oidRSA), []byte{0x05, 0x00}),
		tlv(0x04, k.sign(content)))
	sd := tlv(0x30,
		[]byte{0x02, 0x01, 0x01},
		tlv(0x31, sha),
		tlv(0x30, oid(oidData)),
		tlv(0xA0, k.cert.Raw),
		tlv(0x31, signer))
	return tlv(0x30, oid(oidSignedData), tlv(0xA0, sd))
}

// ---------------------------------------------------------------------------- v2 (APK Signature Scheme v2)

func lp(b []byte) []byte {
	out := make([]byte, 4, 4+len(b))
	binary.LittleEndian.PutUint32(out, uint32(len(b)))
	return append(out, b...)
}

func u32(v uint32) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, v); return b }

// v2Digest is the v2 content digest: each section (the entries, the central directory, the EOCD) cut
// into 1 MB chunks, each chunk hashed, then the chunk hashes hashed.
type v2Digest struct{ chunks [][]byte }

func (d *v2Digest) section(r io.Reader) error {
	buf := make([]byte, 1<<20)
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			h := sha256.New()
			h.Write([]byte{0xa5})
			h.Write(u32(uint32(n)))
			h.Write(buf[:n])
			d.chunks = append(d.chunks, h.Sum(nil))
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (d *v2Digest) sum() []byte {
	h := sha256.New()
	h.Write([]byte{0x5a})
	h.Write(u32(uint32(len(d.chunks))))
	for _, c := range d.chunks {
		h.Write(c)
	}
	return h.Sum(nil)
}

func v2ContentDigest(apk []byte, cdOff, cdEnd, eocdPos, sigBlockOff int) []byte {
	eocd := bytes.Clone(apk[eocdPos:])
	binary.LittleEndian.PutUint32(eocd[16:], uint32(sigBlockOff))
	var d v2Digest
	for _, sec := range [][]byte{apk[:sigBlockOff], apk[cdOff:cdEnd], eocd} {
		d.section(bytes.NewReader(sec))
	}
	return d.sum()
}

func v2Sign(apk []byte, k *Key) ([]byte, error) {
	eocdPos, cdOff, cdSize, err := findEOCD(apk)
	if err != nil {
		return nil, err
	}
	digest := v2ContentDigest(apk, cdOff, cdOff+cdSize, eocdPos, cdOff)
	block := v2Block(digest, k)
	eocd := bytes.Clone(apk[eocdPos:])
	binary.LittleEndian.PutUint32(eocd[16:], uint32(cdOff+len(block)))
	out := make([]byte, 0, len(apk)+len(block))
	out = append(out, apk[:cdOff]...)
	out = append(out, block...)
	out = append(out, apk[cdOff:eocdPos]...)
	return append(out, eocd...), nil
}

// v2Block is the APK Signing Block for a content digest.
func v2Block(digest []byte, k *Key) []byte {
	signedData := append(append(lp(lp(append(u32(sigRSAPKCS1SHA256), lp(digest)...))), lp(lp(k.cert.Raw))...), lp(nil)...)
	signer := append(append(lp(signedData), lp(lp(append(u32(sigRSAPKCS1SHA256), lp(k.sign(signedData))...)))...),
		lp(k.cert.RawSubjectPublicKeyInfo)...)
	value := lp(lp(signer))
	pair := make([]byte, 12, 12+len(value))
	binary.LittleEndian.PutUint64(pair, uint64(4+len(value)))
	binary.LittleEndian.PutUint32(pair[8:], v2BlockID)
	pair = append(pair, value...)
	size := uint64(len(pair) + 8 + 16)
	block := make([]byte, 8, 8+len(pair)+24)
	binary.LittleEndian.PutUint64(block, size)
	block = append(block, pair...)
	block = binary.LittleEndian.AppendUint64(block, size)
	return append(block, apkSigMagic...)
}

// v2Verify re-parses the v2 block independently and returns the signer certificate.
func v2Verify(apk []byte) (*x509.Certificate, error) {
	eocdPos, cdOff, cdSize, err := findEOCD(apk)
	if err != nil {
		return nil, err
	}
	if cdOff < 32 || string(apk[cdOff-16:cdOff]) != apkSigMagic {
		return nil, errf("v2: no APK Signing Block before the central directory")
	}
	size := int(binary.LittleEndian.Uint64(apk[cdOff-24:]))
	blk := cdOff - size - 8
	if blk < 0 || int(binary.LittleEndian.Uint64(apk[blk:])) != size {
		return nil, errf("v2: signing block size fields disagree")
	}
	var v2 []byte
	for p, end := blk+8, cdOff-24; p < end; {
		ln := int(binary.LittleEndian.Uint64(apk[p:]))
		if binary.LittleEndian.Uint32(apk[p+8:]) == v2BlockID {
			v2 = apk[p+12 : p+8+ln]
		}
		p += 8 + ln
	}
	if v2 == nil {
		return nil, errf("v2: no v2 signature in block")
	}
	bad := false
	take := func(b []byte, o int) ([]byte, int) {
		if o+4 > len(b) {
			bad = true
			return nil, o
		}
		n := int(binary.LittleEndian.Uint32(b[o:]))
		if o+4+n > len(b) {
			bad = true
			return nil, o
		}
		return b[o+4 : o+4+n], o + 4 + n
	}
	signers, _ := take(v2, 0)
	signer, _ := take(signers, 0)
	signedData, o := take(signer, 0)
	sigs, o := take(signer, o)
	spki, _ := take(signer, o)
	digests, o2 := take(signedData, 0)
	certs, _ := take(signedData, o2)
	d0, _ := take(digests, 0)
	digest, _ := take(d0, 4)
	s0, _ := take(sigs, 0)
	sig, _ := take(s0, 4)
	certDER, _ := take(certs, 0)
	if bad || len(d0) < 4 || len(s0) < 4 {
		return nil, errf("v2: malformed signer")
	}
	if a, s := binary.LittleEndian.Uint32(d0), binary.LittleEndian.Uint32(s0); a != sigRSAPKCS1SHA256 || s != sigRSAPKCS1SHA256 {
		return nil, errf("v2: unexpected algorithms %#x/%#x", a, s)
	}
	pub, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, errf("v2: public key: %v", err)
	}
	rpub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, errf("v2: not an RSA key")
	}
	h := sha256.Sum256(signedData)
	if err := rsa.VerifyPKCS1v15(rpub, crypto.SHA256, h[:], sig); err != nil {
		return nil, errf("v2: signature does not verify")
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, errf("v2: certificate: %v", err)
	}
	if !bytes.Equal(cert.RawSubjectPublicKeyInfo, spki) {
		return nil, errf("v2: certificate key differs from signer public key")
	}
	if !bytes.Equal(v2ContentDigest(apk, cdOff, cdOff+cdSize, eocdPos, blk), digest) {
		return nil, errf("v2: content digest mismatch")
	}
	return cert, nil
}

// v1Verify checks the JAR signature: CERT.RSA signs CERT.SF with the certificate it carries, CERT.SF
// matches MANIFEST.MF, and MANIFEST.MF lists every other entry with its digest.
func v1Verify(z *zipFile) error {
	mf, sf, rs := z.get("META-INF/MANIFEST.MF"), z.get("META-INF/CERT.SF"), z.get("META-INF/CERT.RSA")
	if mf == nil || sf == nil || rs == nil {
		return errf("v1: signature files missing")
	}
	var ci struct {
		Type    asn1.ObjectIdentifier
		Content asn1.RawValue `asn1:"explicit,tag:0"`
	}
	if _, err := asn1.Unmarshal(rs.data, &ci); err != nil || !ci.Type.Equal(oidSignedData) {
		return errf("v1: CERT.RSA is not PKCS#7 signed data")
	}
	var sd struct {
		Version     int
		DigestAlgs  asn1.RawValue
		Encap       asn1.RawValue
		Certs       asn1.RawValue `asn1:"optional,tag:0"`
		SignerInfos []struct {
			Version   int
			SID       asn1.RawValue
			DigestAlg asn1.RawValue
			SigAlg    asn1.RawValue
			Sig       []byte
		} `asn1:"set"`
	}
	if _, err := asn1.Unmarshal(ci.Content.Bytes, &sd); err != nil || len(sd.SignerInfos) != 1 {
		return errf("v1: CERT.RSA: unexpected structure")
	}
	cert, err := x509.ParseCertificate(sd.Certs.Bytes)
	if err != nil {
		return errf("v1: CERT.RSA certificate: %v", err)
	}
	rpub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok {
		return errf("v1: not an RSA certificate")
	}
	h := sha256.Sum256(sf.data)
	if rsa.VerifyPKCS1v15(rpub, crypto.SHA256, h[:], sd.SignerInfos[0].Sig) != nil {
		return errf("v1: CERT.RSA does not sign CERT.SF")
	}
	var rest []*entry
	for _, e := range z.entries {
		if !isSignatureFile(e.name) {
			rest = append(rest, e)
		}
	}
	wantMF, wantSF := v1Text(rest)
	if !bytes.Equal(wantMF, mf.data) {
		return errf("v1: MANIFEST.MF does not match the entries")
	}
	if !bytes.Equal(wantSF, sf.data) {
		return errf("v1: CERT.SF does not match MANIFEST.MF")
	}
	return nil
}
