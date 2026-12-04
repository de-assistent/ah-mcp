// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/fedorov-xyz/ah-mcp/internal/ah"
	"github.com/fedorov-xyz/ah-mcp/internal/util"
)

const reopenNote = "A placed order (for example from a delivery bundle) is NOT the cart: while it is placed, the cart tools edit the shopping list. " +
	"To change a placed order, call ah_reopen_order first; it then becomes the active order and the cart tools edit it (with confirm=\"yes\"). " +
	"Finish with ah_checkout_preview and ah_checkout_confirm before the closing time, or drop the changes with ah_revert_order."

// placedOrder is a placed order awaiting delivery.
type placedOrder struct {
	OrderID     int     `json:"order_id"`
	Date        string  `json:"date,omitempty"`
	DateDisplay string  `json:"date_display,omitempty"`
	TimeWindow  string  `json:"time_window,omitempty"`
	Status      string  `json:"status,omitempty"`
	Total       float64 `json:"total"`
	Modifiable  bool    `json:"modifiable"`
}

// placedOrders lists the open fulfillments that are not delivered yet.
func (d *Deps) placedOrders(c *call) ([]placedOrder, error) {
	fs, err := c.c.GetFulfillments(c.ctx)
	if err != nil {
		return nil, err
	}
	today := d.today().Format(day)
	var out []placedOrder
	for _, f := range fs {
		if f.Delivery.Slot.Date != "" && f.Delivery.Slot.Date < today {
			continue
		}
		if strings.EqualFold(f.Delivery.Status, "DELIVERED") {
			continue
		}
		out = append(out, placedOrder{OrderID: f.OrderID, Date: f.Delivery.Slot.Date, DateDisplay: f.Delivery.Slot.DateDisplay,
			TimeWindow: f.Delivery.Slot.TimeDisplay, Status: f.StatusDescription, Total: util.Round2(f.TotalPrice), Modifiable: f.Modifiable})
	}
	return out, nil
}

// withPlacedOrders adds the placed orders to a shopping-list view, so a
// client never reads "no order" while one is on its way. Best effort.
func (d *Deps) withPlacedOrders(c *call, v map[string]any) {
	po, err := d.placedOrders(c)
	if err != nil || len(po) == 0 {
		return
	}
	v["placed_orders"] = po
	v["note"] = "No active order, so this is the shopping list basket. But there is a placed order (placed_orders): " +
		"changes here do not reach it. " + reopenNote
}

func (d *Deps) reopenOrderTool() server.ServerTool {
	tool := mcp.NewTool("ah_reopen_order",
		mcp.WithDescription("Open a placed Albert Heijn order (for example the delivery-bundle order) for changes, like \"Wijzigen\" in the AH app. "+
			"Nothing changes in its contents; it becomes the active order, so ah_get_cart shows it and the cart tools edit it. "+reopenNote+
			" Without order_id it takes the only modifiable placed order."),
		mcp.WithInteger("order_id", mcp.Description("The placed order to open (from ah_get_orders or ah_get_cart placed_orders).")),
		annotations("Albert Heijn: Open Placed Order for Changes", false, false, true),
	)
	return server.ServerTool{Tool: tool, Handler: func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var a struct {
			OrderID int `json:"order_id"`
		}
		if r := bind(req, &a); r != nil {
			return r, nil
		}
		c, fail := d.begin(ctx)
		if fail != nil {
			return fail, nil
		}
		s, fail := d.loadCart(c)
		if fail != nil {
			return fail, nil
		}
		if s.mode == modeOrder {
			v := s.view()
			id, _ := strconv.Atoi(s.order.ID)
			if a.OrderID != 0 && a.OrderID != id {
				return toolError(codeInvalid, fmt.Sprintf("order %s is already open for changes; finish it (ah_checkout_confirm) or drop the changes (ah_revert_order) first", s.order.ID), v), nil
			}
			v["note"] = "This order is already the active order and can be edited with the cart tools."
			return ok("Order "+s.order.ID+" is already open for changes.", v), nil
		}
		po, err := d.placedOrders(c)
		if err != nil {
			return d.upstream(c, "get placed orders", err), nil
		}
		var target *placedOrder
		var candidates []placedOrder
		for i := range po {
			if !po[i].Modifiable {
				continue
			}
			candidates = append(candidates, po[i])
			if po[i].OrderID == a.OrderID {
				target = &po[i]
			}
		}
		switch {
		case a.OrderID != 0 && target == nil:
			return toolError(codeNotFound, fmt.Sprintf("order %d is not a placed order that can still be changed", a.OrderID), map[string]any{"placed_orders": util.NonNil(po)}), nil
		case target == nil && len(candidates) == 0:
			return toolError(codeNoOrder, "there is no placed order that can still be changed", map[string]any{"placed_orders": util.NonNil(po)}), nil
		case target == nil && len(candidates) > 1:
			return invalid("more than one placed order can be changed; pass order_id (see placed_orders)"), nil
		case target == nil:
			target = &candidates[0]
		}
		if err := ah.ReopenOrder(ctx, c.c, target.OrderID); err != nil {
			if errors.Is(err, ah.ErrOrderRefused) {
				return toolError(codeUpstream, fmt.Sprintf("Albert Heijn did not open order %d for changes (it may be past its closing time)", target.OrderID), nil), nil
			}
			return d.upstream(c, "open order for changes", err), nil
		}
		d.afterCartMutation(c)
		after, fail := d.loadCart(c)
		if fail != nil {
			return fail, nil
		}
		v := after.view()
		v["note"] = "Order opened for changes. Edit it with the cart tools (confirm=\"yes\"), then place it again with ah_checkout_preview and " +
			"ah_checkout_confirm before the closing time; ah_revert_order drops the changes. Until then it is not certain which version AH delivers."
		return ok(fmt.Sprintf("Order %d is open for changes (%d item(s)).", target.OrderID, len(after.items)), v), nil
	}}
}

func (d *Deps) revertOrderTool() server.ServerTool {
	tool := mcp.NewTool("ah_revert_order",
		mcp.WithDescription("Drop the unconfirmed changes of a reopened Albert Heijn order: it goes back to the version that was placed, like "+
			"\"Wijzigingen annuleren\" in the AH app. Without confirm=\"yes\" it returns a preview."),
		confirmParam(`Must be "yes" to drop the changes, after the user agreed.`),
		annotations("Albert Heijn: Drop Order Changes", false, true, false),
	)
	return server.ServerTool{Tool: tool, Handler: func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var a struct {
			Confirm string `json:"confirm"`
		}
		if r := bind(req, &a); r != nil {
			return r, nil
		}
		c, fail := d.begin(ctx)
		if fail != nil {
			return fail, nil
		}
		s, fail := d.loadCart(c)
		if fail != nil {
			return fail, nil
		}
		if s.mode != modeOrder || s.order == nil || !strings.EqualFold(s.order.State, "REOPENED") {
			return toolError(codeNoOrder, "there is no reopened order with changes to drop", nil), nil
		}
		id, err := strconv.Atoi(s.order.ID)
		if err != nil {
			return toolError(codeUpstream, "active order has no numeric id", nil), nil
		}
		if a.Confirm != "yes" {
			return toolError(codeConfirm, fmt.Sprintf("this drops every change made to order %d since it was reopened", id),
				map[string]any{"preview": s.view()}), nil
		}
		if err := ah.RevertOrder(ctx, c.c, id); err != nil {
			if errors.Is(err, ah.ErrOrderRefused) {
				return toolError(codeUpstream, fmt.Sprintf("Albert Heijn did not drop the changes of order %d", id), nil), nil
			}
			return d.upstream(c, "drop order changes", err), nil
		}
		d.afterCartMutation(c)
		po, _ := d.placedOrders(c)
		return ok(fmt.Sprintf("Changes to order %d dropped; the placed version stands.", id),
			map[string]any{"order_id": id, "placed_orders": util.NonNil(po)}), nil
	}}
}
