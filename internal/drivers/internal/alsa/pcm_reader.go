package alsa

import (
	"errors"
	"io"
)

// eofNotifyReader invokes onEOF once when the underlying reader returns io.EOF.
type eofNotifyReader struct {
	r       io.Reader
	onEOF   func()
	eofSeen bool
}

func (e *eofNotifyReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if (err == io.EOF || errors.Is(err, io.EOF)) && !e.eofSeen {
		e.eofSeen = true
		if e.onEOF != nil {
			e.onEOF()
		}
	}
	return n, err
}

// monoStereoReader duplicates whole S16LE samples, preserving both fragmented
// input and arbitrarily short downstream reads.
type monoStereoReader struct {
	src     io.Reader
	input   [4096]byte
	output  [8192]byte
	carry   int
	pending []byte
	readErr error
}

func (r *monoStereoReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.pending) == 0 && r.readErr == nil {
		n, err := r.src.Read(r.input[r.carry:])
		if n == 0 && err == nil {
			return 0, nil
		}
		n += r.carry
		whole := n &^ 1
		for i := 0; i < whole; i += 2 {
			lo, hi := r.input[i], r.input[i+1]
			copy(r.output[i*2:], []byte{lo, hi, lo, hi})
		}
		r.carry = n - whole
		if r.carry != 0 {
			r.input[0] = r.input[whole]
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
		}
		r.pending = r.output[:whole*2]
		r.readErr = err
	}
	if len(r.pending) == 0 {
		return 0, r.readErr
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}
