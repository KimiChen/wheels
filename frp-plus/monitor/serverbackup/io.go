package serverbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// readFile reads one bounded local file. The operator and the local filesystem
// are trusted, so the path is opened as given and read once. private is the
// tool's one-time input check: the policy and environment files must have mode
// 0600, because template secrets readable by others are a deployment mistake.
func readFile(path string, private bool) (material, error) {
	var out material
	f, e := os.Open(path)
	if e != nil {
		return out, failure("read_failed")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return out, failure("read_failed")
	}
	if private && info.Mode().Perm() != 0600 {
		return out, failure("file_unsafe")
	}
	data, e := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if e != nil {
		return out, failure("read_failed")
	}
	if len(data) > MaxFileBytes {
		return out, failure("limit_exceeded")
	}
	return material{data, info.ModTime().UnixNano()}, nil
}
func Capture(ctx context.Context, p Policy, env map[string]string, forbidden []string) (Snapshot, error) {
	p, e := normalize(p)
	if e != nil {
		return Snapshot{}, e
	}
	// The configuration is parsed and also listed as a dependency. Reading each
	// path once keeps its manifest entry identical to the bytes that were parsed.
	source := map[string]material{}
	read := func(path string) (material, error) {
		if v, ok := source[path]; ok {
			return v, nil
		}
		v, e := readFile(path, false)
		if e == nil {
			source[path] = v
		}
		return v, e
	}
	snapshot, e := build(ctx, p, env, read)
	if e != nil {
		return snapshot, e
	}
	if e = snapshot.protect(forbidden); e != nil {
		return Snapshot{}, e
	}
	return snapshot, nil
}
func build(ctx context.Context, p Policy, env map[string]string, read func(string) (material, error)) (Snapshot, error) {
	out := Snapshot{Policy: p, payload: map[string]material{}}
	main, e := read(p.ConfigFile)
	if e != nil {
		return out, e
	}
	_, cfg, requirements, e := decodeConfig(ctx, p, main.data, env)
	if e != nil {
		return out, e
	}
	paths, db, history, log, e := dependencies(p, cfg)
	if e != nil {
		return out, e
	}
	if len(paths) > MaxFiles {
		return out, failure("limit_exceeded")
	}
	out.Manifest = Manifest{Kind: "frp-server-context", Version: 1, ConfigFile: p.ConfigFile, CWD: p.WorkingDir, PolicyDigest: hash(policyBytes(p)), DatabaseFile: db, HistoryPath: history, HistoryEnabled: history != "", LogPath: log, TemplateRequirements: requirements, Files: []File{}}
	total := 0
	for i, path := range paths {
		if ctx.Err() != nil {
			return out, failure("cancelled")
		}
		m, e := read(path)
		if e != nil {
			return out, e
		}
		total += len(m.data)
		if total > MaxTotalBytes {
			return out, failure("limit_exceeded")
		}
		payload := fmt.Sprintf("context/f%06d", i+1)
		out.payload[path] = m
		out.Manifest.Files = append(out.Manifest.Files, File{path, payload, int64(len(m.data)), hash(m.data), m.mtime})
	}
	raw, _ := json.Marshal(out.Manifest)
	out.Manifest.ContextRevision = hash(raw)
	return out, nil
}
func (s Snapshot) protect(paths []string) error {
	for _, path := range paths {
		if path == "" {
			continue
		}
		if !absolute(path) {
			return failure("input_invalid")
		}
		if reserved(path, s.Manifest.DatabaseFile) || path == s.Manifest.DatabaseFile || path == s.Manifest.LogPath || s.Manifest.HistoryEnabled && within(path, s.Manifest.HistoryPath) {
			return failure("input_conflict")
		}
		for _, f := range s.Manifest.Files {
			if path == f.Path {
				return failure("input_conflict")
			}
		}
	}
	return nil
}
func (s Snapshot) Summary() Summary {
	data, _ := json.Marshal(s.Manifest)
	n := int64(0)
	for _, f := range s.Manifest.Files {
		n += f.Size
	}
	return Summary{"ok", 1, hash(data), s.Manifest.ContextRevision, len(s.Manifest.Files), n}
}
func syncDir(path string) error {
	d, e := os.Open(path)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func WriteSnapshot(path string, s Snapshot) (Summary, error) {
	empty := Summary{}
	if !absolute(path) {
		return empty, failure("output_invalid")
	}
	// Mkdir refuses an existing path, so a snapshot never overwrites anything.
	if e := os.Mkdir(path, 0700); errors.Is(e, os.ErrExist) {
		return empty, failure("output_exists")
	} else if e != nil {
		return empty, failure("write_failed")
	}
	contextDir := filepath.Join(path, "context")
	if os.Mkdir(contextDir, 0700) != nil {
		return empty, failure("write_failed")
	}
	write := func(name string, data []byte) error {
		f, e := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return failure("write_failed")
		}
		_, e = f.Write(data)
		if e == nil {
			e = f.Sync()
		}
		ce := f.Close()
		if e != nil || ce != nil {
			return failure("write_failed")
		}
		return nil
	}
	for _, file := range s.Manifest.Files {
		if e := write(filepath.Join(contextDir, filepath.Base(file.Payload)), s.payload[file.Path].data); e != nil {
			return empty, e
		}
	}
	data, _ := json.Marshal(s.Manifest)
	e := write(filepath.Join(path, "POLICY.json"), policyBytes(s.Policy))
	if e == nil {
		e = write(filepath.Join(path, "CONTEXT.json"), data)
	}
	if e != nil {
		return empty, e
	}
	if syncDir(contextDir) != nil || syncDir(path) != nil || syncDir(filepath.Dir(path)) != nil {
		return empty, failure("write_failed")
	}
	return s.Summary(), nil
}
func ReadSnapshot(ctx context.Context, path, digestValue string, p Policy, env map[string]string) (Snapshot, error) {
	var empty Snapshot
	p, e := normalize(p)
	if e != nil {
		return empty, e
	}
	if !digest(digestValue) {
		return empty, failure("manifest_invalid")
	}
	manifest, e := readFile(filepath.Join(path, "CONTEXT.json"), false)
	if e != nil || hash(manifest.data) != digestValue {
		return empty, failure("manifest_invalid")
	}
	var m Manifest
	if canonical(manifest.data, &m) != nil || m.Version != 1 || m.Kind != "frp-server-context" || len(m.Files) > MaxFiles || len(m.Files) < 1 || m.TemplateRequirements == nil || !digest(m.ContextRevision) {
		return empty, failure("manifest_invalid")
	}
	pol, e := readFile(filepath.Join(path, "POLICY.json"), false)
	if e != nil || !bytes.Equal(pol.data, policyBytes(p)) {
		return empty, failure("policy_mismatch")
	}
	materialized := map[string]material{}
	expected := map[string]bool{"CONTEXT.json": true, "POLICY.json": true, "context": true}
	total := int64(0)
	for i, f := range m.Files {
		if f.Payload != fmt.Sprintf("context/f%06d", i+1) || !p.authorized(f.Path, false) || materialized[f.Path].data != nil || f.Size < 0 || f.Size > MaxFileBytes || !digest(f.SHA256) {
			return empty, failure("manifest_invalid")
		}
		value, e := readFile(filepath.Join(path, f.Payload), false)
		if e != nil || int64(len(value.data)) != f.Size || hash(value.data) != f.SHA256 {
			return empty, failure("payload_invalid")
		}
		total += f.Size
		if total > MaxTotalBytes {
			return empty, failure("limit_exceeded")
		}
		value.mtime = f.MtimeNS
		materialized[f.Path] = value
		expected[f.Payload] = true
	}
	// A sealed directory contains exactly the declared ordinary context, never
	// database snapshots or arbitrary archive-provided paths.
	for _, directory := range []string{"", "context"} {
		d, e := os.Open(filepath.Join(path, directory))
		if e != nil {
			return empty, failure("payload_invalid")
		}
		names, e := d.Readdirnames(MaxFiles + 4)
		d.Close()
		if e != nil && e != io.EOF {
			return empty, failure("payload_invalid")
		}
		for _, name := range names {
			key := filepath.Join(directory, name)
			if !expected[key] {
				return empty, failure("payload_invalid")
			}
			delete(expected, key)
		}
	}
	if len(expected) != 0 {
		return empty, failure("payload_invalid")
	}
	rebuilt, e := build(ctx, p, env, func(path string) (material, error) {
		v, ok := materialized[path]
		if !ok {
			return material{}, failure("dependency_missing")
		}
		return v, nil
	})
	if e != nil {
		return empty, e
	}
	encoded, _ := json.Marshal(rebuilt.Manifest)
	if !bytes.Equal(encoded, manifest.data) || len(rebuilt.payload) != len(materialized) {
		return empty, failure("manifest_mismatch")
	}
	return rebuilt, nil
}
