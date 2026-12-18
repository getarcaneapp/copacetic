package vex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"time"
)

// Minimal OpenVEX v0.2.0 document model covering the fields Copa emits.
// JSON field names, order, and canonical IDs match github.com/openvex/go-vex.

const (
	openVEXContext   = "https://openvex.dev/ns"
	openVEXNamespace = "https://openvex.dev/docs"
)

type vexDocument struct {
	Context    string         `json:"@context"`
	ID         string         `json:"@id"`
	Author     string         `json:"author"`
	Timestamp  *time.Time     `json:"timestamp"`
	Version    int            `json:"version"`
	Tooling    string         `json:"tooling,omitempty"`
	Statements []vexStatement `json:"statements"`
}

type vexStatement struct {
	Vulnerability vexVulnerability `json:"vulnerability"`
	Products      []vexProduct     `json:"products,omitempty"`
	Status        string           `json:"status"`
}

type vexVulnerability struct {
	ID   string `json:"@id,omitempty"`
	Name string `json:"name,omitempty"`
}

type vexComponent struct {
	ID string `json:"@id,omitempty"`
}

type vexProduct struct {
	vexComponent
	Subcomponents []vexComponent `json:"subcomponents,omitempty"`
}

// MarshalJSON writes the document timestamp in UTC (RFC 3339), as go-vex does.
func (d *vexDocument) MarshalJSON() ([]byte, error) {
	type alias vexDocument
	ts := time.Unix(0, 0).UTC().Format(time.RFC3339)
	if d.Timestamp != nil {
		ts = d.Timestamp.UTC().Format(time.RFC3339)
	}
	return json.Marshal(&struct {
		*alias
		Timestamp string `json:"timestamp"`
	}{alias: (*alias)(d), Timestamp: ts})
}

// writeJSON encodes the document indented and without HTML escaping.
func (d *vexDocument) writeJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return fmt.Errorf("encoding vex document: %w", err)
	}
	return nil
}

// canonicalID returns the go-vex canonical document ID. Copa computes it
// before adding statements, so the hash covers only timestamp, version, and
// author. shortcut: statements are not hashed, so hash them here if the ID is
// ever generated after statements are added.
func canonicalID(d *vexDocument) (string, error) {
	if d.Timestamp == nil {
		return "", fmt.Errorf("document timestamp is required to compute canonical hash")
	}
	if len(d.Statements) > 0 {
		return "", fmt.Errorf("canonical ID must be computed before statements are added")
	}
	sum := sha256.Sum256([]byte(strconv.FormatInt(d.Timestamp.Unix(), 10) + ":" + strconv.Itoa(d.Version) + ":" + d.Author))
	return openVEXNamespace + "/public/vex-" + hex.EncodeToString(sum[:]), nil
}
