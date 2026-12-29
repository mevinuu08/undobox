package core

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// Small files and folder listings go into pack files; bigger files are kept
// one by one so the filesystem can share their blocks with the original.
const (
	smallFile  = 256 << 10
	packLimit  = 512 << 20
	packMagic  = "UNDOBOX1"
	recHeader  = sha256.Size + 1 + 4 + 4
	idxRec     = sha256.Size + 8 + 4 + 4 + 1
	cloneExt   = ".c"
	encRaw     = 0
	encZstd    = 1
	loosePack  = -1
	looseClone = -2
)

type loc struct {
	pack       int32 // index into packs, or loosePack / looseClone
	enc        byte
	clen, rlen uint32
	off        int64
}

// store keeps the content of one protected folder, addressed by SHA-256.
// Reading needs no lock. Writing needs the folder lock.
type store struct {
	dir   string
	mu    sync.RWMutex
	idx   map[Hash]loc
	packs []string
	open  map[int32]*os.File
	w     *packWriter
	trees map[Hash][]Entry

	used    int64        // bytes that count against the space limit
	room    atomic.Int64 // bytes that may still be written
	written atomic.Int64
	noClone atomic.Bool
	fail    error // a pack could not be finished, so this save must not count
}

type packWriter struct {
	f    *os.File
	b    *bufio.Writer
	off  int64
	recs map[Hash]loc
}

var (
	zenc, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	zdec, _ = zstd.NewReader(nil, zstd.WithDecoderMaxMemory(1<<30))
)

func openStore(dir string) (*store, error) {
	s := &store{dir: dir}
	for _, d := range []string{"", "packs", "objects", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return s, s.load()
}

func (s *store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeFiles()
	s.idx, s.packs, s.open, s.used = map[Hash]loc{}, nil, map[int32]*os.File{}, 0
	if s.trees == nil {
		s.trees = map[Hash][]Entry{}
	}
	aside := map[string]bool{}
	if b, err := os.ReadFile(filepath.Join(s.dir, "damaged")); err == nil {
		for _, l := range strings.Fields(string(b)) {
			aside[l] = true
		}
	}
	des, err := os.ReadDir(filepath.Join(s.dir, "packs"))
	if err != nil {
		return err
	}
	for _, de := range des {
		name, ok := strings.CutSuffix(de.Name(), ".pack")
		if !ok {
			continue
		}
		recs, err := s.packIndex(name)
		if err != nil {
			continue // damaged pack: its objects count as missing and `check` reports them
		}
		n := int32(len(s.packs))
		s.packs = append(s.packs, name)
		for h, l := range recs {
			if len(aside) > 0 && aside[name+"/"+h.String()] {
				continue
			}
			l.pack = n
			s.idx[h] = l
		}
		if fi, err := de.Info(); err == nil {
			s.used += fi.Size()
		}
	}
	des, err = os.ReadDir(filepath.Join(s.dir, "objects"))
	if err != nil {
		return err
	}
	for _, de := range des {
		name, cloned := strings.CutSuffix(de.Name(), cloneExt)
		h, err := parseHash(name)
		if err != nil {
			continue
		}
		fi, err := de.Info()
		if err != nil || fi.Size() == 0 {
			continue // emptied by a crash or by someone; treat it as missing
		}
		if cloned {
			s.idx[h] = loc{pack: looseClone}
			continue
		}
		s.idx[h] = loc{pack: loosePack}
		s.used += fi.Size()
	}
	return nil
}

func (s *store) closeFiles() {
	for _, f := range s.open {
		f.Close()
	}
}

func (s *store) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeFiles()
	s.open = map[int32]*os.File{}
}

func (s *store) packPath(name string) string { return filepath.Join(s.dir, "packs", name+".pack") }
func (s *store) idxPath(name string) string  { return filepath.Join(s.dir, "packs", name+".idx") }

func (s *store) loosePath(h Hash, cloned bool) string {
	p := filepath.Join(s.dir, "objects", h.String())
	if cloned {
		p += cloneExt
	}
	return p
}

// packIndex reads the index beside a pack, or rebuilds it from the pack.
func (s *store) packIndex(name string) (map[Hash]loc, error) {
	if b, err := os.ReadFile(s.idxPath(name)); err == nil && len(b) >= sha256.Size {
		body, sum := b[:len(b)-sha256.Size], b[len(b)-sha256.Size:]
		if got := sha256.Sum256(body); bytes.Equal(got[:], sum) && len(body)%idxRec == 0 {
			recs := make(map[Hash]loc, len(body)/idxRec)
			for ; len(body) > 0; body = body[idxRec:] {
				recs[Hash(body[:32])] = loc{off: int64(binary.LittleEndian.Uint64(body[32:])),
					clen: binary.LittleEndian.Uint32(body[40:]), rlen: binary.LittleEndian.Uint32(body[44:]), enc: body[48]}
			}
			return recs, nil
		}
	}
	f, err := os.Open(s.packPath(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	magic := make([]byte, len(packMagic))
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != packMagic {
		return nil, errCorrupt
	}
	recs := map[Hash]loc{}
	off := int64(len(packMagic))
	var h [recHeader]byte
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return recs, nil // the end, or a torn tail: keep what is whole
		}
		l := loc{enc: h[32], clen: binary.LittleEndian.Uint32(h[33:]), rlen: binary.LittleEndian.Uint32(h[37:]), off: off + recHeader}
		if n, _ := io.CopyN(io.Discard, r, int64(l.clen)); n != int64(l.clen) {
			return recs, nil
		}
		recs[Hash(h[:32])] = l
		off += recHeader + int64(l.clen)
	}
}

// begin prepares for writing. Leftovers of an interrupted save are removed.
func (s *store) begin(room int64) error {
	s.room.Store(room)
	s.written.Store(0)
	s.w, s.fail = nil, nil
	s.guard(false)
	tmp := filepath.Join(s.dir, "tmp")
	des, err := os.ReadDir(tmp)
	if err != nil {
		return err
	}
	for _, de := range des {
		os.Remove(filepath.Join(tmp, de.Name()))
	}
	return nil
}

// guard makes the folders that hold saved copies read-only while they are not
// in use. A stray `rm -rf` then fails. A determined program can still undo it.
func (s *store) guard(on bool) {
	mode := os.FileMode(0o700)
	if on {
		mode = 0o500
	}
	for _, d := range []string{"packs", "objects"} {
		os.Chmod(filepath.Join(s.dir, d), mode)
	}
}

func (s *store) has(h Hash) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.hasLocked(h)
}

func (s *store) hasLocked(h Hash) bool {
	if _, ok := s.idx[h]; ok {
		return true
	}
	if s.w != nil {
		_, ok := s.w.recs[h]
		return ok
	}
	return false
}

var errNoRoom = errors.New(noteRoom)

func (s *store) reserve(n int64) error {
	if s.room.Add(-n) < 0 {
		s.room.Add(n)
		return errNoRoom
	}
	return nil
}

func tmpName() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// put stores a small piece of content. Folder listings must always fit, so
// they skip the space limit.
func (s *store) put(raw []byte, force bool) (Hash, error) {
	h := Hash(sha256.Sum256(raw))
	if s.has(h) {
		return h, nil
	}
	data, enc := raw, byte(encRaw)
	if len(raw) >= 64 {
		if z := zenc.EncodeAll(raw, make([]byte, 0, len(raw))); len(z) < len(raw)-len(raw)/20 {
			data, enc = z, encZstd
		}
	}
	n := int64(recHeader + len(data))
	if err := s.reserve(n); err != nil && !force {
		return h, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hasLocked(h) {
		return h, nil
	}
	return h, s.appendRec(h, data, enc, uint32(len(raw)))
}

func (s *store) appendRec(h Hash, data []byte, enc byte, rlen uint32) error {
	if s.w != nil && s.w.off > packLimit {
		if err := s.finishPack(); err != nil {
			return err
		}
	}
	if s.w == nil {
		f, err := os.OpenFile(filepath.Join(s.dir, "tmp", tmpName()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		s.w = &packWriter{f: f, b: bufio.NewWriterSize(f, 1<<20), off: int64(len(packMagic)), recs: map[Hash]loc{}}
		s.w.b.WriteString(packMagic)
	}
	var hd [recHeader]byte
	copy(hd[:], h[:])
	hd[32] = enc
	binary.LittleEndian.PutUint32(hd[33:], uint32(len(data)))
	binary.LittleEndian.PutUint32(hd[37:], rlen)
	s.w.b.Write(hd[:])
	if _, err := s.w.b.Write(data); err != nil {
		return err
	}
	s.w.recs[h] = loc{off: s.w.off + recHeader, clen: uint32(len(data)), rlen: rlen, enc: enc}
	s.w.off += recHeader + int64(len(data))
	s.written.Add(recHeader + int64(len(data)))
	crashPoint("pack-write")
	return nil
}

// finishPack makes the pack durable and only then gives it its real name.
func (s *store) finishPack() (err error) {
	w := s.w
	if w == nil {
		return s.fail
	}
	defer func() {
		if err != nil {
			s.fail = err
		}
	}()
	s.w = nil
	err = w.b.Flush()
	if err == nil {
		err = w.f.Sync()
	}
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(w.f.Name())
		return err
	}
	crashPoint("pack-synced")
	name := tmpName()
	os.Chmod(w.f.Name(), 0o400)
	if err := os.Rename(w.f.Name(), s.packPath(name)); err != nil {
		return err
	}
	b := make([]byte, 0, len(w.recs)*idxRec+sha256.Size)
	for h, l := range w.recs {
		b = append(b, h[:]...)
		b = binary.LittleEndian.AppendUint64(b, uint64(l.off))
		b = binary.LittleEndian.AppendUint32(b, l.clen)
		b = binary.LittleEndian.AppendUint32(b, l.rlen)
		b = append(b, l.enc)
	}
	sum := sha256.Sum256(b)
	if err := os.WriteFile(s.idxPath(name), append(b, sum[:]...), 0o400); err != nil {
		os.Remove(s.idxPath(name)) // only a shortcut; it can be rebuilt
	}
	n := int32(len(s.packs))
	s.packs = append(s.packs, name)
	s.used += w.off
	for h, l := range w.recs {
		l.pack = n
		s.idx[h] = l
	}
	return syncDir(filepath.Join(s.dir, "packs"))
}

func (s *store) commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.finishPack(); err != nil {
		return err
	}
	if s.fail != nil { // an earlier pack of this save was lost
		return s.fail
	}
	return syncDir(filepath.Join(s.dir, "objects"))
}

type savedFile struct {
	hash        Hash
	size, mtime int64
	unstable    bool // it kept changing while it was being read
}

// saveFile stores one file's content. It reads the file again if it changes
// meanwhile, so half-written content is only kept when nothing else works.
func (s *store) saveFile(path string) (sf savedFile, err error) {
	for try := 0; try < 3; try++ {
		var stable bool
		if sf, stable, err = s.saveOnce(path); err != nil || stable {
			return sf, err
		}
	}
	sf.unstable = true
	return sf, nil
}

func (s *store) saveOnce(path string) (sf savedFile, stable bool, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNoFollow, 0)
	if err != nil {
		return sf, false, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return sf, false, err
	}
	if !before.Mode().IsRegular() {
		return sf, false, fmt.Errorf("%s", noteOdd)
	}
	same := func() bool {
		after, err := f.Stat()
		return err == nil && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) && sf.size == before.Size()
	}
	sf.mtime = before.ModTime().UnixNano()
	if before.Size() <= smallFile {
		raw, err := io.ReadAll(io.LimitReader(f, 4*smallFile))
		if err != nil {
			return sf, false, err
		}
		sf.size = int64(len(raw))
		sf.hash, err = s.put(raw, false)
		return sf, same(), err
	}

	tmp := filepath.Join(s.dir, "tmp", tmpName())
	cloned := false
	if !s.noClone.Load() {
		if err := cloneInto(f, tmp); err == nil {
			cloned = true
		} else {
			s.noClone.Store(true) // this disk cannot do it; do not try for every file
		}
	}
	defer os.Remove(tmp) // does nothing once the file has been moved into place
	h := sha256.New()
	var out *os.File
	if cloned {
		if out, err = os.OpenFile(tmp, os.O_RDWR, 0); err != nil {
			return sf, false, err
		}
		sf.size, err = io.CopyBuffer(struct{ io.Writer }{h}, struct{ io.Reader }{out}, make([]byte, 1<<20))
	} else {
		if err := s.reserve(before.Size()); err != nil {
			return sf, false, err
		}
		if out, err = os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
			return sf, false, err
		}
		sf.size, err = io.CopyBuffer(io.MultiWriter(out, h), struct{ io.Reader }{f}, make([]byte, 1<<20))
	}
	if err != nil {
		out.Close()
		return sf, false, err
	}
	copy(sf.hash[:], h.Sum(nil))
	stable = same()
	if s.has(sf.hash) {
		out.Close()
		if !cloned {
			s.room.Add(before.Size())
		}
		return sf, stable, nil
	}
	err = out.Sync()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return sf, false, err
	}
	os.Chmod(tmp, 0o400)
	crashPoint("object-rename")
	if err := os.Rename(tmp, s.loosePath(sf.hash, cloned)); err != nil {
		return sf, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cloned {
		s.idx[sf.hash] = loc{pack: looseClone}
	} else {
		s.idx[sf.hash] = loc{pack: loosePack}
		s.used += sf.size
		s.written.Add(sf.size)
	}
	return sf, stable, nil
}

// packFile returns an open pack. Handles stay open for speed.
func (s *store) packFile(n int32) (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.open[n]; f != nil {
		return f, nil
	}
	if len(s.open) >= 64 {
		s.closeFiles()
		s.open = map[int32]*os.File{}
	}
	f, err := os.Open(s.packPath(s.packs[n]))
	if err == nil {
		s.open[n] = f
	}
	return f, err
}

// find looks an object up, reading the index again once in case another
// process tidied the store meanwhile.
func (s *store) find(h Hash) (loc, error) {
	for try := 0; ; try++ {
		s.mu.RLock()
		l, ok := s.idx[h]
		s.mu.RUnlock()
		if ok {
			return l, nil
		}
		if try > 0 || s.w != nil {
			return l, fmt.Errorf("%w: a saved copy is missing", errCorrupt)
		}
		if err := s.load(); err != nil {
			return l, err
		}
	}
}

func (s *store) readRec(l loc) ([]byte, error) {
	b := make([]byte, l.clen)
	for try := 0; ; try++ {
		f, err := s.packFile(l.pack)
		if err != nil {
			return nil, err
		}
		if _, err = f.ReadAt(b, l.off); err == nil {
			return b, nil
		} else if !errors.Is(err, os.ErrClosed) || try > 5 {
			return nil, err
		}
	}
}

// get returns content after checking it against its hash.
func (s *store) get(h Hash) ([]byte, error) {
	l, err := s.find(h)
	if err != nil {
		return nil, err
	}
	var raw []byte
	if l.pack < 0 {
		raw, err = os.ReadFile(s.loosePath(h, l.pack == looseClone))
	} else {
		raw, err = s.readRec(l)
		if errors.Is(err, os.ErrNotExist) { // tidied away by another process: look again
			if err := s.load(); err != nil {
				return nil, err
			}
			if l, err = s.find(h); err != nil {
				return nil, err
			}
			raw, err = s.readRec(l)
		}
		if err == nil && l.enc == encZstd {
			raw, err = zdec.DecodeAll(raw, make([]byte, 0, l.rlen))
		}
	}
	if err != nil {
		return nil, err
	}
	if Hash(sha256.Sum256(raw)) != h {
		return nil, errCorrupt
	}
	return raw, nil
}

// writeTo puts content into a new file at out. The file only counts once
// writeTo returns without an error, which includes a hash check.
func (s *store) writeTo(h Hash, out *os.File) error {
	l, err := s.find(h)
	if err != nil {
		return err
	}
	if l.pack >= 0 {
		raw, err := s.get(h)
		if err == nil {
			_, err = out.Write(raw)
		}
		return err
	}
	in, err := os.Open(s.loosePath(h, l.pack == looseClone))
	if err != nil {
		return err
	}
	defer in.Close()
	sum := sha256.New()
	if cloneRange(in, out) == nil {
		_, err = io.CopyBuffer(struct{ io.Writer }{sum}, struct{ io.Reader }{in}, make([]byte, 1<<20))
	} else {
		_, err = io.CopyBuffer(io.MultiWriter(out, sum), struct{ io.Reader }{in}, make([]byte, 1<<20))
	}
	if err == nil && Hash(sum.Sum(nil)) != h {
		err = errCorrupt
	}
	return err
}

func (s *store) tree(h Hash) ([]Entry, error) {
	s.mu.RLock()
	es, ok := s.trees[h]
	s.mu.RUnlock()
	if ok {
		return es, nil
	}
	raw, err := s.get(h)
	if err != nil {
		return nil, err
	}
	if es, err = decodeTree(raw); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if len(s.trees) > 50000 {
		s.trees = map[Hash][]Entry{}
	}
	s.trees[h] = es
	s.mu.Unlock()
	return es, nil
}

// mark collects everything reachable from a folder listing.
func (s *store) mark(root Hash, live map[Hash]bool) error {
	if live[root] {
		return nil
	}
	es, err := s.tree(root)
	if err != nil {
		return err
	}
	live[root] = true
	for i := range es {
		switch es[i].Kind {
		case KindFile:
			live[es[i].Hash] = true
		case KindDir:
			if err := s.mark(es[i].Hash, live); err != nil {
				return err
			}
		}
	}
	return nil
}

// sweep deletes what no snapshot needs any more. New packs are complete before
// old ones go, so stopping at any moment loses nothing.
func (s *store) sweep(live map[Hash]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.finishPack(); err != nil {
		return err
	}
	liveBytes := make([]int64, len(s.packs))
	byPack := make([][]Hash, len(s.packs))
	for h, l := range s.idx {
		if l.pack < 0 {
			if !live[h] {
				os.Remove(s.loosePath(h, l.pack == looseClone))
			}
		} else if live[h] {
			liveBytes[l.pack] += recHeader + int64(l.clen)
			byPack[l.pack] = append(byPack[l.pack], h)
		}
	}
	var old []int
	for n, name := range s.packs {
		fi, err := os.Stat(s.packPath(name))
		if err != nil {
			continue
		}
		if size := fi.Size(); size < 8<<20 || liveBytes[n] < size/2 {
			old = append(old, n)
		}
	}
	if len(old) == 1 && liveBytes[old[0]] > 0 {
		if fi, err := os.Stat(s.packPath(s.packs[old[0]])); err == nil && liveBytes[old[0]] >= fi.Size()/2 {
			old = nil // one small, mostly useful pack: nothing to gain
		}
	}
	for _, n := range old {
		f, err := os.Open(s.packPath(s.packs[n]))
		if err != nil {
			return err
		}
		for _, h := range byPack[n] {
			l := s.idx[h]
			b := make([]byte, l.clen)
			if _, err = f.ReadAt(b, l.off); err == nil {
				err = s.appendRec(h, b, l.enc, l.rlen)
			}
			if err != nil {
				f.Close()
				return err
			}
		}
		f.Close()
	}
	names := append([]string(nil), s.packs...)
	if err := s.finishPack(); err != nil {
		return err
	}
	crashPoint("sweep")
	s.closeFiles()
	s.open = map[int32]*os.File{}
	for _, n := range old {
		os.Remove(s.packPath(names[n]))
		os.Remove(s.idxPath(names[n]))
	}
	return nil
}

// badLists adds the folder listings under h that cannot be read.
func (s *store) badLists(h Hash, bad []Hash) []Hash {
	es, err := s.tree(h)
	if err != nil {
		return append(bad, h)
	}
	for _, e := range es {
		if e.Kind == KindDir {
			bad = s.badLists(e.Hash, bad)
		}
	}
	return bad
}

// setAside makes the store forget damaged objects.
func (s *store) setAside(bad []Hash) error {
	if len(bad) == 0 {
		return nil
	}
	s.guard(false)
	defer s.guard(true)
	var list strings.Builder
	old, _ := os.ReadFile(filepath.Join(s.dir, "damaged"))
	list.Write(old)
	for _, h := range bad {
		if l, err := s.find(h); err != nil {
			continue
		} else if l.pack >= 0 {
			fmt.Fprintf(&list, "%s/%s\n", s.packs[l.pack], h)
		} else if err := os.Remove(s.loosePath(h, l.pack == looseClone)); err != nil {
			return err
		}
	}
	if err := writeAtomic(filepath.Join(s.dir, "damaged"), []byte(list.String()), 0o600); err != nil {
		return err
	}
	return s.load()
}

// verify reads one object and compares it with its hash.
func (s *store) verify(h Hash) error {
	l, err := s.find(h)
	if err != nil {
		return err
	}
	if l.pack >= 0 {
		_, err = s.get(h)
		return err
	}
	in, err := os.Open(s.loosePath(h, l.pack == looseClone))
	if err != nil {
		return err
	}
	defer in.Close()
	sum := sha256.New()
	if _, err := io.CopyBuffer(struct{ io.Writer }{sum}, struct{ io.Reader }{in}, make([]byte, 1<<20)); err != nil {
		return err
	}
	if Hash(sum.Sum(nil)) != h {
		return errCorrupt
	}
	return nil
}
