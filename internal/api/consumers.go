package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"strings"
)

// scope is what a consumer may read.
type scope string

const (
	statusRead  scope = "status:read"  // the public projection, for the status page
	monitorRead scope = "monitor:read" // owner detail, for Vista and Tide
)

// consumer is a caller of the API; its token is in the environment under the Cove key Key.
type consumer struct {
	Name   string
	Key    string
	Scopes []scope
}

// consumers are the API's callers; adding one takes a line here, a Cove key and a compose line.
var consumers = []consumer{
	{Name: "mobasity-web", Key: "SHARED_SONAR_MOBASITY_WEB_TOKEN", Scopes: []scope{statusRead}},
	{Name: "vista", Key: "SHARED_SONAR_VISTA_TOKEN", Scopes: []scope{statusRead, monitorRead}},
	{Name: "tide", Key: "SHARED_SONAR_TIDE_TOKEN", Scopes: []scope{monitorRead}},
}

// minTokenLength is the shortest token the API accepts from Cove.
const minTokenLength = 32

// credential is a consumer and its token's digest; the token itself isn't kept.
type credential struct {
	consumer consumer
	digest   [sha256.Size]byte
}

// loadCredentials reads each token, refusing a missing, short or shared one so a deploy without it fails.
func loadCredentials(getenv func(string) string, list []consumer) ([]credential, error) {
	creds := make([]credential, 0, len(list))
	for _, c := range list {
		token := strings.TrimSpace(getenv(c.Key))
		switch {
		case token == "":
			return nil, fmt.Errorf("api: %s's token, %s, isn't set: create it in Cove (generate %s 64) and pass it through in docker-compose.yml", c.Name, c.Key, c.Key)
		case len(token) < minTokenLength:
			return nil, fmt.Errorf("api: %s's token, %s, is %d characters; it needs at least %d: generate a new one in Cove (generate %s 64)", c.Name, c.Key, len(token), minTokenLength, c.Key)
		}
		digest := sha256.Sum256([]byte(token))
		for _, other := range creds {
			// A shared token would be identified as one consumer only, with that consumer's scopes.
			if other.digest == digest {
				return nil, fmt.Errorf("api: %s's token, %s, is the same as %s's (%s): each consumer needs its own: generate a new one in Cove (generate %s 64)", c.Name, c.Key, other.consumer.Name, other.consumer.Key, c.Key)
			}
		}
		creds = append(creds, credential{consumer: c, digest: digest})
	}
	return creds, nil
}

// identify returns the token's consumer, comparing every digest in constant time.
func identify(creds []credential, token string) (consumer, bool) {
	digest := sha256.Sum256([]byte(token))
	var found consumer
	ok := false
	for _, c := range creds {
		if subtle.ConstantTimeCompare(digest[:], c.digest[:]) == 1 {
			found, ok = c.consumer, true
		}
	}
	return found, ok
}

func (c consumer) may(s scope) bool {
	for _, have := range c.Scopes {
		if have == s {
			return true
		}
	}
	return false
}

// ConsumerInfo is a consumer as `sonar consumers` shows it: whether its token is usable, never the token.
type ConsumerInfo struct {
	Name   string
	Key    string
	Scopes []string
	Token  string // "present", "missing" or "too short"
}

// Consumers describes every consumer and its token's state.
func Consumers(getenv func(string) string) []ConsumerInfo {
	out := make([]ConsumerInfo, 0, len(consumers))
	for _, c := range consumers {
		info := ConsumerInfo{Name: c.Name, Key: c.Key, Token: "present"}
		for _, s := range c.Scopes {
			info.Scopes = append(info.Scopes, string(s))
		}
		switch token := strings.TrimSpace(getenv(c.Key)); {
		case token == "":
			info.Token = "missing"
		case len(token) < minTokenLength:
			info.Token = "too short"
		}
		out = append(out, info)
	}
	return out
}
