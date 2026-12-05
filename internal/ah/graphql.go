// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ah

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// GraphQLError is a GraphQL answer with errors. AH redacts the messages of
// its subgraphs ("Subgraph errors redacted"), so the paths are what tells
// which field failed; they hold field names and list indexes only.
type GraphQLError struct {
	Message string
	Paths   []string
}

func (e *GraphQLError) Error() string {
	if len(e.Paths) == 0 {
		return "graphql error: " + e.Message
	}
	return fmt.Sprintf("graphql error at %s: %s", strings.Join(e.Paths, ", "), e.Message)
}

// graphQLPartial runs a query and decodes data into out even when AH also
// returned errors (GraphQL sets a failed nullable field to null and reports
// it). It returns the errors as *GraphQLError, or a transport error.
func graphQLPartial(ctx context.Context, c GraphQLDoer, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
			Path    []any  `json:"path"`
		} `json:"errors"`
	}
	body := map[string]any{"query": query}
	if vars != nil {
		body["variables"] = vars
	}
	if err := c.DoRequest(ctx, http.MethodPost, "/graphql", body, &resp); err != nil {
		return err
	}
	if len(resp.Data) > 0 && string(resp.Data) != "null" {
		if err := json.Unmarshal(resp.Data, out); err != nil {
			return fmt.Errorf("decode graphql response: %w", err)
		}
	}
	if len(resp.Errors) == 0 {
		return nil
	}
	ge := &GraphQLError{Message: resp.Errors[0].Message}
	for _, e := range resp.Errors {
		if len(e.Path) == 0 {
			continue
		}
		parts := make([]string, 0, len(e.Path))
		for _, p := range e.Path {
			parts = append(parts, fmt.Sprint(p))
		}
		ge.Paths = append(ge.Paths, strings.Join(parts, "."))
	}
	return ge
}
