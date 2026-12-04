// free signals: https://194-242-56-10.sslip.io/m/gh
// Package statetree implements the experimental authenticated current-state map.
// No released network commits these roots. Store mutations and root publication
// must belong to the same transaction; abort on any error.
package statetree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/craigderington/constella/explorer/internal/blake2b"
)

const (
	RefSize     = 66
	KeySize     = 34
	MaxNodeSize = 132
	MaxSteps    = 256
	EmptyDepth  = 257
)

type Hash = [32]byte
type Location = [KeySize]byte

// Ref commits to both a subtree's position and its contents.
type Ref struct {
	Depth  uint16
	Prefix Hash
	Hash   Hash
}

// Store returns owned record bytes. A missing node is a local integrity error,
// never a proof that an account is absent. Transactions are the caller's duty.
type Store interface {
	Get(Location) ([]byte, error)
	Put(Location, []byte) error
	Delete(Location) error
}

type Tree struct {
	Store Store
	Ref   Ref
}

type Step struct {
	Depth   uint16
	Sibling Ref
}

type Proof struct {
	Terminal Ref
	Value    Hash
	Steps    []Step
}

var ErrInvalid = errors.New("invalid state tree record or proof")

func Empty() Ref                  { return Ref{Depth: EmptyDepth} }
func bit(key Hash, n uint16) byte { return (key[n/8] >> (7 - n%8)) & 1 }
func shared(a, b Hash, limit uint16) uint16 {
	var n uint16
	for n < limit && bit(a, n) == bit(b, n) {
		n++
	}
	return n
}
func prefix(key Hash, depth uint16) Hash {
	if depth == 256 {
		return key
	}
	if depth%8 != 0 {
		key[depth/8] &= byte(0xff << (8 - depth%8))
	}
	clear(key[(depth+7)/8:])
	return key
}
func (r Ref) valid() bool {
	if r.Depth == EmptyDepth {
		return r.Prefix == (Hash{}) && r.Hash == (Hash{})
	}
	return r.Depth <= 256 && prefix(r.Prefix, r.Depth) == r.Prefix
}
func (r Ref) Encode() ([]byte, error) {
	if !r.valid() {
		return nil, ErrInvalid
	}
	b := binary.BigEndian.AppendUint16(make([]byte, 0, RefSize), r.Depth)
	b = append(b, r.Prefix[:]...)
	return append(b, r.Hash[:]...), nil
}
func DecodeRef(b []byte) (Ref, error) {
	if len(b) != RefSize {
		return Ref{}, ErrInvalid
	}
	r := Ref{Depth: binary.BigEndian.Uint16(b)}
	copy(r.Prefix[:], b[2:34])
	copy(r.Hash[:], b[34:])
	if !r.valid() {
		return Ref{}, ErrInvalid
	}
	return r, nil
}
func (r Ref) location() Location {
	var b Location
	binary.BigEndian.PutUint16(b[:2], r.Depth)
	copy(b[2:], r.Prefix[:])
	return b
}
func digest(domain string, b []byte) Hash { return blake2b.Sum256(append([]byte(domain), b...)) }
func (r Ref) Root() (Hash, error) {
	b, err := r.Encode()
	if err != nil {
		return Hash{}, err
	}
	if r.Depth == EmptyDepth {
		return digest("CSTL-STATE1-EMPTY", nil), nil
	}
	return digest("CSTL-STATE1-ROOT", b), nil
}
func children(r Ref, b []byte) ([2]Ref, error) {
	var c [2]Ref
	if len(b) != MaxNodeSize {
		return c, ErrInvalid
	}
	var err error
	c[0], err = DecodeRef(b[:RefSize])
	if err != nil {
		return c, err
	}
	c[1], err = DecodeRef(b[RefSize:])
	if err != nil {
		return c, err
	}
	if !validChildren(r, c) {
		return c, ErrInvalid
	}
	return c, nil
}
func validChildren(r Ref, c [2]Ref) bool {
	if r.Depth >= 256 {
		return false
	}
	for i, child := range c {
		if !child.valid() || child.Depth > 256 || child.Depth <= r.Depth ||
			shared(r.Prefix, child.Prefix, r.Depth) != r.Depth || bit(child.Prefix, r.Depth) != byte(i) {
			return false
		}
	}
	return true
}
func nodeHash(r Ref, data []byte) (Hash, error) {
	if !r.valid() || r.Depth > 256 {
		return Hash{}, ErrInvalid
	}
	domain := "CSTL-STATE1-LEAF"
	if r.Depth == 256 {
		if len(data) != 32 {
			return Hash{}, ErrInvalid
		}
	} else {
		if _, err := children(r, data); err != nil {
			return Hash{}, err
		}
		domain = "CSTL-STATE1-BRANCH"
	}
	loc := r.location()
	b := append(loc[:], data...)
	return digest(domain, b), nil
}
func (t *Tree) read(r Ref) ([]byte, error) {
	if t.Store == nil || !r.valid() || r.Depth > 256 {
		return nil, ErrInvalid
	}
	b, err := t.Store.Get(r.location())
	if err != nil {
		return nil, err
	}
	h, err := nodeHash(r, b)
	if err != nil || h != r.Hash {
		return nil, ErrInvalid
	}
	return b, nil
}
func (t *Tree) write(r Ref, b []byte) (Ref, error) {
	if t.Store == nil {
		return Ref{}, ErrInvalid
	}
	h, err := nodeHash(r, b)
	if err != nil {
		return Ref{}, err
	}
	r.Hash = h
	return r, t.Store.Put(r.location(), b)
}
func (t *Tree) branch(r Ref, c [2]Ref) (Ref, error) {
	if !validChildren(r, c) {
		return Ref{}, ErrInvalid
	}
	left, err := c[0].Encode()
	if err != nil {
		return Ref{}, err
	}
	right, err := c[1].Encode()
	if err != nil {
		return Ref{}, err
	}
	return t.write(r, append(left, right...))
}

type pathEntry struct {
	ref       Ref
	child     [2]Ref
	direction byte
}

func (t *Tree) Set(key, value Hash) error { return t.change(key, &value) }
func (t *Tree) Delete(key Hash) error     { return t.change(key, nil) }
func (t *Tree) change(key Hash, value *Hash) error {
	if t.Store == nil || !t.Ref.valid() {
		return ErrInvalid
	}
	path := make([]pathEntry, 0, 32)
	next := t.Ref
	var err error
	for {
		if next.Depth == EmptyDepth {
			if value == nil {
				return nil
			}
			next, err = t.write(Ref{Depth: 256, Prefix: key}, value[:])
			if err != nil {
				return err
			}
			break
		}
		data, readErr := t.read(next)
		if readErr != nil {
			return readErr
		}
		common := shared(key, next.Prefix, next.Depth)
		if common < next.Depth {
			if value == nil {
				return nil
			}
			leaf, err := t.write(Ref{Depth: 256, Prefix: key}, value[:])
			if err != nil {
				return err
			}
			var c [2]Ref
			dir := bit(key, common)
			c[dir], c[1-dir] = leaf, next
			next, err = t.branch(Ref{Depth: common, Prefix: prefix(key, common)}, c)
			if err != nil {
				return err
			}
			break
		}
		if next.Depth == 256 {
			if value != nil {
				if bytes.Equal(value[:], data) {
					return nil
				}
				next, err = t.write(next, value[:])
				if err != nil {
					return err
				}
			} else {
				if err := t.Store.Delete(next.location()); err != nil {
					return err
				}
				next = Empty()
				if len(path) > 0 {
					p := path[len(path)-1]
					path = path[:len(path)-1]
					next = p.child[1-p.direction]
					if err := t.Store.Delete(p.ref.location()); err != nil {
						return err
					}
				}
			}
			break
		}
		if len(path) == MaxSteps {
			return ErrInvalid
		}
		c, err := children(next, data)
		if err != nil {
			return err
		}
		dir := bit(key, next.Depth)
		path = append(path, pathEntry{next, c, dir})
		next = c[dir]
	}
	for i := len(path) - 1; i >= 0; i-- {
		p := path[i]
		p.child[p.direction] = next
		next, err = t.branch(p.ref, p.child)
		if err != nil {
			return err
		}
	}
	t.Ref = next
	return nil
}

func (t *Tree) Get(key Hash) (Hash, bool, Proof, error) {
	p := Proof{Terminal: t.Ref}
	if !t.Ref.valid() {
		return Hash{}, false, p, ErrInvalid
	}
	for {
		next := p.Terminal
		if next.Depth == EmptyDepth {
			return Hash{}, false, p, nil
		}
		b, err := t.read(next)
		if err != nil {
			return Hash{}, false, p, err
		}
		if shared(key, next.Prefix, next.Depth) < next.Depth {
			return Hash{}, false, p, nil
		}
		if next.Depth == 256 {
			copy(p.Value[:], b)
			return p.Value, true, p, nil
		}
		if len(p.Steps) == MaxSteps {
			return Hash{}, false, p, ErrInvalid
		}
		c, err := children(next, b)
		if err != nil {
			return Hash{}, false, p, err
		}
		dir := bit(key, next.Depth)
		p.Steps = append(p.Steps, Step{next.Depth, c[1-dir]})
		p.Terminal = c[dir]
	}
}
func (p Proof) shape() bool {
	if len(p.Steps) > MaxSteps || !p.Terminal.valid() || (p.Terminal.Depth == EmptyDepth && len(p.Steps) != 0) {
		return false
	}
	if p.Terminal.Depth != 256 && p.Value != (Hash{}) {
		return false
	}
	for i, s := range p.Steps {
		if s.Depth >= 256 || !s.Sibling.valid() || s.Sibling.Depth > 256 || s.Sibling.Depth <= s.Depth || s.Depth >= p.Terminal.Depth ||
			(i > 0 && p.Steps[i-1].Depth >= s.Depth) {
			return false
		}
	}
	return true
}

// Verify establishes membership/absence relative to expected, not the validity
// of the chain or publisher that supplied expected.
func (p Proof) Verify(expected, key Hash) (Hash, bool, error) {
	if !p.shape() {
		return Hash{}, false, ErrInvalid
	}
	next := p.Terminal
	found := next.Depth == 256 && next.Prefix == key
	if found {
		h, err := nodeHash(next, p.Value[:])
		if err != nil || h != next.Hash {
			return Hash{}, false, ErrInvalid
		}
	} else if p.Value != (Hash{}) || (next.Depth <= 256 && shared(key, next.Prefix, next.Depth) == next.Depth) {
		return Hash{}, false, ErrInvalid
	}
	for i := len(p.Steps) - 1; i >= 0; i-- {
		s := p.Steps[i]
		parent := Ref{Depth: s.Depth, Prefix: prefix(key, s.Depth)}
		var c [2]Ref
		dir := bit(key, s.Depth)
		c[dir], c[1-dir] = next, s.Sibling
		if !validChildren(parent, c) {
			return Hash{}, false, ErrInvalid
		}
		left, _ := c[0].Encode()
		right, _ := c[1].Encode()
		h, err := nodeHash(parent, append(left, right...))
		if err != nil {
			return Hash{}, false, err
		}
		parent.Hash = h
		next = parent
	}
	root, err := next.Root()
	if err != nil || root != expected {
		return Hash{}, false, ErrInvalid
	}
	return p.Value, found, nil
}
func (p Proof) Encode() ([]byte, error) {
	if !p.shape() {
		return nil, ErrInvalid
	}
	r, _ := p.Terminal.Encode()
	b := append([]byte("STP1"), r...)
	b = append(b, p.Value[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(p.Steps)))
	for _, s := range p.Steps {
		b = binary.BigEndian.AppendUint16(b, s.Depth)
		r, _ := s.Sibling.Encode()
		b = append(b, r...)
	}
	return b, nil
}
func DecodeProof(b []byte) (Proof, error) {
	var p Proof
	if len(b) < 104 || string(b[:4]) != "STP1" {
		return p, ErrInvalid
	}
	n := int(binary.BigEndian.Uint16(b[102:104]))
	if n > MaxSteps || len(b) != 104+n*68 {
		return p, ErrInvalid
	}
	var err error
	p.Terminal, err = DecodeRef(b[4:70])
	if err != nil {
		return p, err
	}
	copy(p.Value[:], b[70:102])
	for i := range n {
		r, err := DecodeRef(b[106+i*68 : 172+i*68])
		if err != nil {
			return p, err
		}
		p.Steps = append(p.Steps, Step{binary.BigEndian.Uint16(b[104+i*68 : 106+i*68]), r})
	}
	if !p.shape() {
		return p, fmt.Errorf("proof path: %w", ErrInvalid)
	}
	return p, nil
}
