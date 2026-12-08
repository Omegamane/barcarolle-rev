package apicodec

import "testing"

// FuzzOpen: a request body from anyone on the LAN is decoded and opened without panicking.
func FuzzOpen(f *testing.F) {
	d, h, _ := Seal([]byte{0x80}, DefaultToken)
	f.Add(EncodeForm(d, h))
	f.Add("d=&h=")
	f.Add("d=AAAA&h=" + h)
	f.Fuzz(func(t *testing.T, body string) {
		d, h, err := DecodeForm(body)
		if err != nil {
			return
		}
		OpenValue(d, h, DefaultToken)
		UnpackToken([]byte(body))
	})
}
