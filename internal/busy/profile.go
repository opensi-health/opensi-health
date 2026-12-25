package busy

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
)

// module is how the names of this program's own functions begin.
const module = "github.com/opensi-health/opensi-health/"

// collector is what the runtime's clearing of memory is called in a report.
const collector = "clearing memory"

// stack is one place where the program was seen, innermost function first,
// and how often.
type stack struct {
	names []string
	n     int64
}

// top is the functions seen most often. Of a stack it counts each of our own
// functions once; one with none of ours is counted under where it began.
func top(stacks []stack, keep int) []Line {
	var all int64

	count := map[string]int64{}

	for _, s := range stacks {
		all += s.n

		for name := range named(s.names) {
			count[name] += s.n
		}
	}

	out := make([]Line, 0, len(count))
	for name, n := range count {
		out = append(out, Line{Name: name, Share: float64(n) / float64(all)})
	}

	slices.SortFunc(out, func(a, b Line) int {
		if a.Share != b.Share {
			if a.Share > b.Share {
				return -1
			}

			return 1
		}

		return strings.Compare(a.Name, b.Name)
	})

	return out[:min(keep, len(out))]
}

func named(names []string) map[string]bool {
	out := map[string]bool{}

	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "runtime.gcBgMarkWorker"), strings.HasPrefix(n, "runtime.gcAssistAlloc"):
			return map[string]bool{collector: true}
		case strings.HasPrefix(n, module):
			out[n[strings.LastIndexByte(n, '/')+1:]] = true
		case strings.HasPrefix(n, "main."):
			out[n] = true
		}
	}

	if len(out) == 0 && len(names) > 0 {
		out[names[len(names)-1]] = true
	}

	return out
}

var errProfile = errors.New("the profile could not be read")

// read takes the stacks out of a profile of runtime/pprof: a packed protocol
// buffer (github.com/google/pprof/proto/profile.proto), of which it needs the
// samples (2), locations (4), functions (5) and names (6).
func read(b []byte) ([]stack, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(z)
	if err != nil {
		return nil, err
	}

	type sample struct {
		at []uint64
		n  int64
	}

	var (
		samples   []sample
		locations = map[uint64][]uint64{} // functions of a location, innermost first
		functions = map[uint64]uint64{}   // the number of its name
		table     []string
	)

	err = fields(raw, func(num, _ uint64, msg []byte) error {
		switch num {
		case 2:
			var s sample

			err := fields(msg, func(num, v uint64, packed []byte) error {
				switch {
				case num == 1 && packed != nil:
					return varints(packed, func(v uint64) { s.at = append(s.at, v) })
				case num == 1:
					s.at = append(s.at, v)
				case num == 2 && packed != nil:
					first := true

					return varints(packed, func(v uint64) {
						if first {
							s.n, first = int64(v), false
						}
					})
				case num == 2 && s.n == 0:
					s.n = int64(v)
				}

				return nil
			})

			samples = append(samples, s)

			return err
		case 4:
			var (
				id    uint64
				calls []uint64
			)

			err := fields(msg, func(num, v uint64, line []byte) error {
				switch num {
				case 1:
					id = v
				case 4:
					return fields(line, func(num, v uint64, _ []byte) error {
						if num == 1 {
							calls = append(calls, v)
						}

						return nil
					})
				}

				return nil
			})

			locations[id] = calls

			return err
		case 5:
			var id, name uint64

			err := fields(msg, func(num, v uint64, _ []byte) error {
				switch num {
				case 1:
					id = v
				case 2:
					name = v
				}

				return nil
			})

			functions[id] = name

			return err
		case 6:
			table = append(table, string(msg))
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	out := make([]stack, 0, len(samples))

	for _, s := range samples {
		st := stack{n: s.n}

		for _, at := range s.at {
			for _, f := range locations[at] {
				if i := functions[f]; i < uint64(len(table)) {
					st.names = append(st.names, table[i])
				}
			}
		}

		out = append(out, st)
	}

	return out, nil
}

// fields gives each field of a message: a number, or the bytes of what has a
// length.
func fields(b []byte, each func(num, v uint64, msg []byte) error) error {
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return errProfile
		}

		b = b[n:]

		var (
			v   uint64
			msg []byte
		)

		switch key & 7 {
		case 0:
			if v, n = binary.Uvarint(b); n <= 0 {
				return errProfile
			}

			b = b[n:]
		case 2:
			size, n := binary.Uvarint(b)
			if n <= 0 || size > uint64(len(b)-n) {
				return errProfile
			}

			msg, b = b[n:n+int(size)], b[n+int(size):]
		default:
			return errProfile
		}

		if err := each(key>>3, v, msg); err != nil {
			return err
		}
	}

	return nil
}

func varints(b []byte, each func(uint64)) error {
	for len(b) > 0 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			return errProfile
		}

		each(v)

		b = b[n:]
	}

	return nil
}
