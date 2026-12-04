// Copyright (C) the gwillem/appie-go contributors
// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Adapted from github.com/gwillem/appie-go/order.go @ 65f41abdeaffb4b990cc35525cc0f20837102e1c (AGPL-3.0):
// the orderReopen and orderRevert mutations, here with our own operation
// names and without the client-side order state.

package ah

import (
	"context"
	"errors"
	"fmt"
)

// From gwillem/appie-go@65f41ab (order.go; its integration test reopens a
// placed order, edits it and reverts it against the real API). orderReopen ran
// on a real order on 2026-12-05.
// UNVERIFIED: orderRevert has not been run by this server.
const (
	reopenMutation = `mutation MCPOrderReopen($id: Int!) {
  orderReopen(id: $id) { status errorMessage }
}`
	revertMutation = `mutation MCPOrderRevert($id: Int!) {
  orderRevert(id: $id) { status errorMessage }
}`
)

// ErrOrderRefused means AH answered the reopen or revert with a status
// other than SUCCESS (for example: past the closing time).
var ErrOrderRefused = errors.New("ah: Albert Heijn refused the order change")

// ReopenOrder opens a placed (SUBMITTED) order for changes: it becomes the
// account's active order (state REOPENED), which the cart tools then edit.
// AH expects the changes to be confirmed again (checkout) before the
// order's closing time.
func ReopenOrder(ctx context.Context, c GraphQLDoer, orderID int) error {
	return orderMutation(ctx, c, reopenMutation, "orderReopen", orderID)
}

// RevertOrder drops the unconfirmed changes of a reopened order: it goes
// back to the placed version and stops being the active order.
func RevertOrder(ctx context.Context, c GraphQLDoer, orderID int) error {
	return orderMutation(ctx, c, revertMutation, "orderRevert", orderID)
}

func orderMutation(ctx context.Context, c GraphQLDoer, query, field string, orderID int) error {
	var resp map[string]struct {
		Status       string `json:"status"`
		ErrorMessage string `json:"errorMessage"`
	}
	if err := c.DoGraphQL(ctx, query, map[string]any{"id": orderID}, &resp); err != nil {
		return err
	}
	if r := resp[field]; r.Status != "SUCCESS" {
		// AH's message may name the order or the customer: not returned.
		return fmt.Errorf("%w (%s)", ErrOrderRefused, field)
	}
	return nil
}
