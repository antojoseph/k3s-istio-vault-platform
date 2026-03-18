package spiffeutil

import (
	"fmt"
	"strings"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
)

func ParseID(value string) (spiffeid.ID, error) {
	id, err := spiffeid.FromString(strings.TrimSpace(value))
	if err != nil {
		return spiffeid.ID{}, fmt.Errorf("parse spiffe id %q: %w", value, err)
	}
	return id, nil
}

func ParseIDs(values []string) ([]spiffeid.ID, error) {
	ids := make([]spiffeid.ID, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		id, err := ParseID(value)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no SPIFFE IDs configured")
	}
	return ids, nil
}

func AuthorizerForStrings(values []string) (tlsconfig.Authorizer, error) {
	ids, err := ParseIDs(values)
	if err != nil {
		return nil, err
	}
	if len(ids) == 1 {
		return tlsconfig.AuthorizeID(ids[0]), nil
	}
	return tlsconfig.AuthorizeOneOf(ids...), nil
}
