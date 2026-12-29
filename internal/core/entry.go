// Package core is UndoBox's engine: it saves the state of a folder, compares
// saved states, and puts files back.
package core

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"strings"
)

type Hash [sha256.Size]byte

func (h Hash) String() string { return hex.EncodeToString(h[:]) }

func parseHash(s string) (h Hash, err error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h) {
		return h, errors.New("bad hash")
	}
	copy(h[:], b)
	return h, nil
}

const (
	KindFile    = 'f'
	KindDir     = 'd'
	KindLink    = 'l'
	KindUnsaved = 'x' // it exists, but its content is not in the store
)

// Entry is one thing in a folder. For a directory, Hash names its own list of
// entries, so an unchanged subfolder costs nothing in the next snapshot.
type Entry struct {
	Name  string
	Kind  byte
	Mode  uint32 // unix permission bits, with setuid/setgid/sticky
	Size  int64
	MTime int64
	Hash  Hash
	Link  string
	Was   byte   // for KindUnsaved: f, d or o (something else)
	Note  string // for KindUnsaved: the reason, in plain words
}

const (
	noteLocked = "no permission to read it"
	noteSkip   = "skipped because of your skip rule"
	noteBig    = "larger than the file size limit"
	noteRoom   = "no room left for saved copies"
	noteCloud  = "stored online only, not on this computer"
	noteOdd    = "a special file, not a normal one"
)

func (e *Entry) locked() bool { return e.Kind == KindUnsaved && e.Note == noteLocked }

func isDirLike(e *Entry) bool {
	return e != nil && (e.Kind == KindDir || e.Kind == KindUnsaved && e.Was == 'd')
}

func modeBits(m fs.FileMode) uint32 {
	b := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		b |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		b |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		b |= 0o1000
	}
	return b
}

// entryMode is what undo gives back. A program that runs as its owner (setuid)
// must not start running as the person who presses Undo, so that mark is only
// kept on their own files.
func entryMode(fi fs.FileInfo) uint32 {
	m := modeBits(fi.Mode())
	if m&0o6000 != 0 && fi.Mode().IsRegular() {
		if mine, myGroup := ownership(fi); !mine {
			m &^= 0o6000
		} else if !myGroup {
			m &^= 0o2000
		}
	}
	return m
}

func fileMode(b uint32) fs.FileMode {
	m := fs.FileMode(b & 0o777)
	if b&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if b&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if b&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

// sameThing compares what undo can restore. Modification time is left out: a
// file that was only touched does not count as changed.
func sameThing(a, b *Entry) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindFile:
		return a.Hash == b.Hash && a.Mode == b.Mode
	case KindDir:
		return a.Mode == b.Mode
	case KindLink:
		return a.Link == b.Link
	}
	return a.Was == b.Was && a.Mode == b.Mode && (a.Was == 'd' || a.Size == b.Size && a.MTime == b.MTime)
}

var errCorrupt = errors.New("saved data is damaged")

func putStr(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

type reader struct {
	b   []byte
	bad bool
}

func (r *reader) uint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) int() int64 {
	v, n := binary.Varint(r.b)
	if n <= 0 {
		r.bad, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.b)) {
		r.bad, r.b = true, nil
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) str() string { return string(r.take(r.uint())) }

func (r *reader) byte() byte {
	if b := r.take(1); len(b) == 1 {
		return b[0]
	}
	return 0
}

func (r *reader) hash() (h Hash) { copy(h[:], r.take(uint64(len(h)))); return }

func encodeTree(es []Entry) []byte {
	b := make([]byte, 0, 64*len(es)+1)
	b = append(b, 1) // format version
	for i := range es {
		e := &es[i]
		b = append(b, e.Kind)
		b = putStr(b, e.Name)
		b = binary.AppendUvarint(b, uint64(e.Mode))
		switch e.Kind {
		case KindFile:
			b = binary.AppendVarint(b, e.Size)
			b = binary.AppendVarint(b, e.MTime)
			b = append(b, e.Hash[:]...)
		case KindDir:
			b = append(b, e.Hash[:]...)
		case KindLink:
			b = putStr(b, e.Link)
		default:
			b = append(b, e.Was)
			b = putStr(b, e.Note)
			b = binary.AppendVarint(b, e.Size)
			b = binary.AppendVarint(b, e.MTime)
		}
	}
	return b
}

func decodeTree(b []byte) ([]Entry, error) {
	r := reader{b: b}
	if r.byte() != 1 {
		return nil, errCorrupt
	}
	var es []Entry
	for len(r.b) > 0 {
		e := Entry{Kind: r.byte(), Name: r.str(), Mode: uint32(r.uint())}
		switch e.Kind {
		case KindFile:
			e.Size, e.MTime, e.Hash = r.int(), r.int(), r.hash()
		case KindDir:
			e.Hash = r.hash()
		case KindLink:
			e.Link = r.str()
		case KindUnsaved:
			e.Was, e.Note, e.Size, e.MTime = r.byte(), r.str(), r.int(), r.int()
		default:
			return nil, errCorrupt
		}
		if e.Name == "" || e.Name == "." || e.Name == ".." || strings.ContainsAny(e.Name, badInName) {
			return nil, errCorrupt // no disk has such a name; it could lead elsewhere
		}
		es = append(es, e)
	}
	if r.bad {
		return nil, errCorrupt
	}
	return es, nil
}
