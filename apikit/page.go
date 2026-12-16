package apikit

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
)

type PageInput struct {
	Cursor string `query:"cursor"`
	Limit  int    `query:"limit" default:"20" minimum:"1" maximum:"100"`
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
	HasMore    bool    `json:"has_more"`
}

func EncodeCursor(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func DecodeCursor(s string, v any) error {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || !json.Valid(raw) || dec.Decode(v) != nil {
		return Err(422, "invalid_request", "Invalid cursor")
	}
	return nil
}
