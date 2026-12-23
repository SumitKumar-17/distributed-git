package chaos

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand"
)

// The generator builds git objects and packs in process, so a push costs no
// git subprocess on the client side. The node still runs real `git
// index-pack`, connectivity checks and ref transactions on them, so a
// malformed object would fail the push.

const (
	typCommit = 1
	typTree   = 2
	typBlob   = 3
)

type obj struct {
	typ  int
	data []byte
}

func (o obj) sha() []byte {
	h := sha1.New()
	name := map[int]string{typCommit: "commit", typTree: "tree", typBlob: "blob"}[o.typ]
	fmt.Fprintf(h, "%s %d\x00", name, len(o.data))
	h.Write(o.data)
	return h.Sum(nil)
}

// Commit is a generated commit and the objects it introduces.
type Commit struct {
	SHA  string
	Pack []byte
}

// MakeCommit builds a commit with parent (empty for a root commit), one blob
// whose size is drawn from rng and a unique message, and returns it with a
// pack of exactly its three new objects (a thin pack: the parent is not in
// it, the node has the parent because the push's old value points at it).
func MakeCommit(rng *rand.Rand, parent, msg string) Commit {
	blob := make([]byte, 16+rng.Intn(3000))
	for i := range blob {
		blob[i] = byte('a' + rng.Intn(26))
	}
	b := obj{typBlob, blob}
	var tree bytes.Buffer
	tree.WriteString("100644 f.txt\x00")
	tree.Write(b.sha())
	t := obj{typTree, tree.Bytes()}
	var c bytes.Buffer
	fmt.Fprintf(&c, "tree %x\n", t.sha())
	if parent != "" {
		fmt.Fprintf(&c, "parent %s\n", parent)
	}
	c.WriteString("author c <c@c> 1700000000 +0000\ncommitter c <c@c> 1700000000 +0000\n\n")
	c.WriteString(msg + "\n")
	co := obj{typCommit, c.Bytes()}
	return Commit{SHA: hex.EncodeToString(co.sha()), Pack: encodePack([]obj{co, t, b})}
}

func encodePack(objs []obj) []byte {
	var out bytes.Buffer
	out.WriteString("PACK")
	binary.Write(&out, binary.BigEndian, uint32(2))
	binary.Write(&out, binary.BigEndian, uint32(len(objs)))
	for _, o := range objs {
		n := len(o.data)
		first := byte(o.typ<<4) | byte(n&0x0f)
		n >>= 4
		if n > 0 {
			first |= 0x80
		}
		out.WriteByte(first)
		for n > 0 {
			bt := byte(n & 0x7f)
			n >>= 7
			if n > 0 {
				bt |= 0x80
			}
			out.WriteByte(bt)
		}
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		zw.Write(o.data)
		zw.Close()
		out.Write(z.Bytes())
	}
	sum := sha1.Sum(out.Bytes())
	out.Write(sum[:])
	return out.Bytes()
}
