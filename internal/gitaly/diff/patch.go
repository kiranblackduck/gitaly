package diff

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"

	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
)

// PatchParser defines the parser state required for parsing diffs. Patch output from a git diff
// family command is parsed line by line. Patches are delimited by git diff headers.
type PatchParser struct {
	// reader contains the patch output for a diff command.
	reader *bufio.Reader
	// rawInfo specifies the list of patches in the expected parsing order.
	rawInfo []Raw
	// patchLimit specifies the max byte size of an individual patch. If exceeded, the patch data
	// is pruned.
	patchLimit int32
	// objectHash specifies the format of the object IDs.
	objectHash git.ObjectHash
	// diff contains the last parsed diff and is reused for every patch.
	diff Diff
	// err records any error encountered during parsing operations.
	err error
	// nextSrcPath stores the path of the next patch to be parsed. A patch only gets read once the
	// parser is processing the corresponding raw entry. Raw output that does not have matching
	// patch output is treated as an empty patch.
	nextSrcPath []byte
}

// NewPatchParser initializes and returns a new diff parser.
func NewPatchParser(reader io.Reader, rawInfo []Raw, patchLimit int32, objectHash git.ObjectHash) *PatchParser {
	return &PatchParser{
		reader:     bufio.NewReader(reader),
		rawInfo:    rawInfo,
		patchLimit: patchLimit,
		objectHash: objectHash,
	}
}

// Parse parses a single diff. It returns true if successful, false if it finished parsing all
// diffs or when it encounters an error, in which case use Parser.Err() to get the error.
func (p *PatchParser) Parse() bool {
	if len(p.rawInfo) == 0 {
		// If there is nothing left to parse, there should also be no remaining patch output to
		// consume. Discard any remaining output just to be sure.
		_, _ = io.Copy(io.Discard, p.reader)
		return false
	}

	raw := p.rawInfo[0]
	p.rawInfo = p.rawInfo[1:]

	// Type changes are reflected in Git diff output as a removal followed by an addition. The raw
	// diff info is used to define the expected order of parsed diff output and provide mode and
	// OID info. This also allows responses to be sent for diffs with no patch output. Therefore,
	// the type change status must be handled specially to maintain the correct expected order.
	if raw.Status == 'T' {
		addedRaw := raw
		addedRaw.SrcMode = 0
		addedRaw.SrcOID = p.objectHash.ZeroOID.String()
		addedRaw.Status = 'A'

		raw.DstMode = 0
		raw.DstOID = p.objectHash.ZeroOID.String()
		raw.Status = 'R'

		p.rawInfo = append([]Raw{addedRaw}, p.rawInfo...)
	}

	p.diff.Reset()
	p.diff.FromID = raw.SrcOID
	p.diff.ToID = raw.DstOID
	p.diff.FromPath = raw.SrcPath
	p.diff.ToPath = raw.DstPath
	if p.diff.ToPath == nil {
		// raw.DstPath only exists for copied or renamed files, but we've been expecting
		// it to be always populated prior to this change.
		p.diff.ToPath = raw.SrcPath
	}
	p.diff.OldMode = raw.SrcMode
	p.diff.NewMode = raw.DstMode

	if p.nextSrcPath == nil {
		srcPath, err := readDiffHeaderFromPath(p.reader)
		if err != nil && !errors.Is(err, io.EOF) {
			p.err = fmt.Errorf("read diff header: %w", err)
			return false
		}
		p.nextSrcPath = srcPath
	}

	if bytes.Equal(p.nextSrcPath, raw.SrcPath) {
		p.nextSrcPath = nil

		if err := readNextDiff(p.reader, &p.diff, false); err != nil {
			p.err = fmt.Errorf("read diff content: %w", err)
			return false
		}

		p.diff.PatchSize = int32(len(p.diff.Patch))
		if p.patchLimit != 0 && p.diff.PatchSize > p.patchLimit {
			p.diff.TooLarge = true
			p.diff.ClearPatch()
		}
	}

	return true
}

// Diff returns a successfully parsed diff. It should be called only when Parser.Parse() returns
// true. The return value is valid only until the next call to Parser.Parse().
func (p *PatchParser) Diff() *Diff {
	return &p.diff
}

// Err returns the error encountered (if any) when parsing the diff stream. It should be called
// only when Parser.Parse() returns false.
func (p *PatchParser) Err() error {
	return p.err
}

// Raw defines raw formatted diff output. See https://git-scm.com/docs/diff-format#_raw_output_format.
type Raw struct {
	SrcMode int32
	DstMode int32
	SrcOID  string
	DstOID  string
	Status  byte
	Score   int32
	SrcPath []byte
	DstPath []byte
}

// ToBytes output a raw diff line in the nul-delimited format.
func (r Raw) ToBytes() []byte {
	var raw bytes.Buffer

	raw.WriteString(fmt.Sprintf(":%06o %06o %s %s %c",
		r.SrcMode, r.DstMode, r.SrcOID, r.DstOID, r.Status))

	if r.Status == 'R' || r.Status == 'C' {
		raw.WriteString(fmt.Sprintf("%03d", r.Score))
	}

	raw.WriteByte(0x00)
	raw.Write(r.SrcPath)

	if len(r.DstPath) > 0 {
		raw.WriteByte(0x00)
		raw.Write(r.DstPath)
	}

	raw.WriteByte(0x00)

	return raw.Bytes()
}

// RawFromBytes parses raw diff format lines provided in b, returning a slice of
// parsed entries. It is expected that raw lines are produced with the "-z" option,
// that is, NUL characters (0x00) are used to delimit within each line and between lines.
// https://git-scm.com/docs/diff-format
func RawFromBytes(lines []byte) (parsed []Raw, err error) {
	if len(lines) == 0 {
		return parsed, nil
	}

	// parseInt32 interprets b as a string, and converts it into an int32 of the specified base.
	parseInt32 := func(b []byte, base int) (int32, error) {
		out, err := strconv.ParseUint(string(b), base, 32)
		return int32(out), err
	}

	// advance iterates through b beginning at start until the current byte
	// matches delim, at which point the matching index is returned.
	advance := func(b []byte, start int, delim byte) int {
		for i := start; i < len(b); i++ {
			if b[i] == delim {
				return i
			}
		}

		return start
	}

	// parseLine parses a raw format line by maintaining a sliding window bounded
	// by [start:end] through the line. The window starts at the end of the previous
	// window, up to the next expected delimiter as defined in the raw format
	// documentation.
	//
	// The index of the next expected line is returned. The caller should check whether
	// there are more lines to parse.
	parseLine := func(start int) (next int, r Raw, err error) {
		start++ // skip colon

		end := advance(lines, start, ' ')
		r.SrcMode, err = parseInt32(lines[start:end], 8)
		if err != nil {
			return next, r, fmt.Errorf("parse src mode at %d: %w", start, err)
		}
		start = end + 1

		end = advance(lines, start, ' ')
		r.DstMode, err = parseInt32(lines[start:end], 8)
		if err != nil {
			return next, r, fmt.Errorf("parse dst mode at %d: %w", start, err)
		}
		start = end + 1

		end = advance(lines, start, ' ')
		r.SrcOID = string(lines[start:end])
		start = end + 1

		end = advance(lines, start, ' ')
		r.DstOID = string(lines[start:end])
		start = end + 1

		end = advance(lines, start, 0x00)
		r.Status = lines[start]
		if end > start+1 {
			// has score
			r.Score, err = parseInt32(lines[start+1:end], 10)
			if err != nil {
				return next, r, fmt.Errorf("parse score at %d: %w", start, err)
			}
		}
		start = end + 1

		end = advance(lines, start, 0x00)
		r.SrcPath = lines[start:end]
		start = end + 1

		if r.Status == 'R' || r.Status == 'C' {
			end = advance(lines, start, 0x00)
			r.DstPath = lines[start:end]
			start = end + 1
		}

		return start, r, nil
	}

	start := 0
	for {
		if lines[start] != ':' {
			return nil, fmt.Errorf("expected line starting at index %d but input appears malformed: %s", start, lines)
		}

		end, raw, err := parseLine(start)
		if err != nil {
			return nil, fmt.Errorf("parse raw line: %w", err)
		}

		parsed = append(parsed, raw)

		if end >= len(lines) {
			break
		}

		start = end
	}

	return parsed, nil
}
