package devcoord

import (
	"errors"
	"io"
	"os"
	"time"
)

type ownLine struct {
	text   string
	until  <-chan struct{}
	failed chan<- error
}

func writeOwnLines(stderr *os.File, lines <-chan ownLine, ended <-chan struct{}, before func(string)) {
	for {
		select {
		case <-ended:
			return
		case line := <-lines:
			if before != nil {
				before(line.text)
			}
			select {
			case <-ended:
				return
			case <-line.until:
				continue
			default:
			}
			if _, err := stderr.WriteString(line.text); err != nil && line.failed != nil {
				line.failed <- err
			}
		}
	}
}

type relay struct {
	reader, writer *os.File
	done           chan struct{}
}

type relays []*relay

func relayStreams(stdout, stderr *os.File) (*os.File, *os.File, relays, error) {
	var all relays
	outInfo, outShared := shared(stdout)
	errInfo, errShared := shared(stderr)
	viteOut, viteErr := stdout, stderr
	if outShared {
		r, err := startRelay(stdout)
		if err != nil {
			return nil, nil, all, err
		}
		all, viteOut = append(all, r), r.writer
	}
	switch {
	case outShared && errShared && os.SameFile(outInfo, errInfo):

		viteErr = viteOut
	case errShared:
		r, err := startRelay(stderr)
		if err != nil {
			return nil, nil, all, err
		}
		all, viteErr = append(all, r), r.writer
	}
	return viteOut, viteErr, all, nil
}

func shared(stream *os.File) (os.FileInfo, bool) {
	info, err := stream.Stat()
	return info, err == nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0
}

func startRelay(destination *os.File) (*relay, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	r := &relay{reader: reader, writer: writer, done: make(chan struct{})}

	go func() {
		defer close(r.done)

		_, _ = io.Copy(destination, reader)
		_ = reader.Close()
	}()
	return r, nil
}

func (rs relays) closeWriters() error {
	var errs []error
	for _, r := range rs {
		errs = append(errs, r.writer.Close())
	}
	return errors.Join(errs...)
}

func (rs relays) finish() {
	bound := time.NewTimer(killGrace)
	defer bound.Stop()
	for _, r := range rs {
		select {
		case <-r.done:
		case <-bound.C:
			for _, r := range rs {
				_ = r.reader.Close()
			}
			return
		}
	}
}
