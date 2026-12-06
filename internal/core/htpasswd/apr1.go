package htpasswd

import (
	"crypto/md5"
	"crypto/subtle"
	"strings"
)

const itoa64 = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const magic = "$apr1$"

// Apr1 returns the Apache MD5-crypt hash "$apr1$<salt>$<hash>" of pass.
// Only the first 8 bytes of salt are used.
func Apr1(pass, salt string) string {
	if len(salt) > 8 {
		salt = salt[:8]
	}
	p, s := []byte(pass), []byte(salt)

	alt := md5.New()
	alt.Write(p)
	alt.Write(s)
	alt.Write(p)
	altSum := alt.Sum(nil)

	ctx := md5.New()
	ctx.Write(p)
	ctx.Write([]byte(magic))
	ctx.Write(s)
	for n := len(p); n > 0; n -= 16 {
		if n > 16 {
			ctx.Write(altSum)
		} else {
			ctx.Write(altSum[:n])
		}
	}
	for n := len(p); n > 0; n >>= 1 {
		if n&1 == 1 {
			ctx.Write([]byte{0})
		} else if len(p) > 0 {
			ctx.Write(p[:1])
		} else {
			ctx.Write([]byte{0})
		}
	}
	sum := ctx.Sum(nil)

	for i := 0; i < 1000; i++ {
		c := md5.New()
		if i&1 == 1 {
			c.Write(p)
		} else {
			c.Write(sum)
		}
		if i%3 != 0 {
			c.Write(s)
		}
		if i%7 != 0 {
			c.Write(p)
		}
		if i&1 == 1 {
			c.Write(sum)
		} else {
			c.Write(p)
		}
		sum = c.Sum(nil)
	}

	var b strings.Builder
	b.WriteString(magic + salt + "$")
	enc := func(a, bb, c byte) {
		v := uint(a)<<16 | uint(bb)<<8 | uint(c)
		for i := 0; i < 4; i++ {
			b.WriteByte(itoa64[v&0x3f])
			v >>= 6
		}
	}
	enc(sum[0], sum[6], sum[12])
	enc(sum[1], sum[7], sum[13])
	enc(sum[2], sum[8], sum[14])
	enc(sum[3], sum[9], sum[15])
	enc(sum[4], sum[10], sum[5])
	v := uint(sum[11])
	for i := 0; i < 2; i++ {
		b.WriteByte(itoa64[v&0x3f])
		v >>= 6
	}
	return b.String()
}

// Verify reports whether pass matches the apr1 hash.
func Verify(hash, pass string) bool {
	rest, ok := strings.CutPrefix(hash, magic)
	if !ok {
		return false
	}
	salt, _, ok := strings.Cut(rest, "$")
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(Apr1(pass, salt)), []byte(hash)) == 1
}
