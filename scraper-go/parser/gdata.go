package parser

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// GDataMaxGIDs is the most galleries one gdata request may ask for.
const GDataMaxGIDs = 25

// GDataVersion is the version information gdata reports for one gallery.
type GDataVersion struct {
	GID   int64
	Token string
	// FirstGID is the first version of the chain. gdata omits first_gid for
	// a first version, so it is the gallery's own gid then.
	FirstGID int64
	// CurrentGID / CurrentToken name the latest version when this gallery
	// has been replaced; 0 / "" when it is the latest itself.
	CurrentGID   int64
	CurrentToken string
	// Error is gdata's per-gallery error ("Key missing, or incorrect key
	// provided."); the other fields are unset then.
	Error string
}

// BuildGDataRequest returns the api.php body asking for the given galleries.
func BuildGDataRequest(gids []int64, tokens []string) ([]byte, error) {
	if len(gids) != len(tokens) || len(gids) == 0 || len(gids) > GDataMaxGIDs {
		return nil, fmt.Errorf("gdata: %d gids / %d tokens, want 1..%d each", len(gids), len(tokens), GDataMaxGIDs)
	}
	list := make([][2]any, len(gids))
	for i := range gids {
		list[i] = [2]any{gids[i], tokens[i]}
	}
	return json.Marshal(map[string]any{"method": "gdata", "gidlist": list, "namespace": 1})
}

// flexInt64 decodes a JSON number or numeric string; gdata sends gids as
// numbers in "gid" and as strings in first_gid / current_gid / parent_gid.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if s == "" {
			*f = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexInt64(n)
	return nil
}

// ParseGData decodes a gdata response. A response-level error (e.g. a
// malformed request) is returned as an error.
func ParseGData(body string) ([]GDataVersion, error) {
	var resp struct {
		Error     string `json:"error"`
		GMetadata []struct {
			GID        flexInt64 `json:"gid"`
			Token      string    `json:"token"`
			Error      string    `json:"error"`
			ParentGID  flexInt64 `json:"parent_gid"`
			FirstGID   flexInt64 `json:"first_gid"`
			CurrentGID flexInt64 `json:"current_gid"`
			CurrentKey string    `json:"current_key"`
		} `json:"gmetadata"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		return nil, fmt.Errorf("gdata: decode response: %w", err)
	}
	if resp.Error != "" {
		return nil, fmt.Errorf("gdata: %s", resp.Error)
	}
	out := make([]GDataVersion, 0, len(resp.GMetadata))
	for _, m := range resp.GMetadata {
		v := GDataVersion{GID: int64(m.GID), Token: m.Token}
		switch {
		case m.Error != "":
			v.Error = m.Error
		case m.FirstGID != 0:
			v.FirstGID = int64(m.FirstGID)
		case m.ParentGID == 0:
			v.FirstGID = v.GID
		default:
			// A newer version without first_gid would make the chain unknown.
			v.Error = "parent_gid without first_gid"
		}
		if v.Error == "" && m.CurrentGID != 0 && int64(m.CurrentGID) != v.GID {
			if m.CurrentKey == "" {
				v.Error = "current_gid without current_key"
			} else {
				v.CurrentGID = int64(m.CurrentGID)
				v.CurrentToken = m.CurrentKey
			}
		}
		out = append(out, v)
	}
	return out, nil
}
