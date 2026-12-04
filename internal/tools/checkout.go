// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/fedorov-xyz/ah-mcp/internal/ah"
	"github.com/fedorov-xyz/ah-mcp/internal/util"
)

const checkoutNote = "Placing an order is always paid at delivery (PAY_AT_DELIVERY: the customer pays the driver by card), so placing it moves no money. " +
	"Only an existing active order can be placed: a delivery/pickup slot must already be chosen in the AH app (or come from a delivery bundle)."

// placedStates are order states in which the order is already placed and
// nothing waits for a confirmation.
var placedStates = map[string]bool{"SUBMITTED": true, "CONFIRMED": true}

// checkoutState loads the active order, its checkout overview and the
// fingerprint that binds a confirmation to it.
func (d *Deps) checkoutState(c *call) (*cartState, *ah.Checkout, string, *mcp.CallToolResult) {
	s, fail := d.loadCart(c)
	if fail != nil {
		return nil, nil, "", fail
	}
	if s.mode != modeOrder || s.order == nil {
		return nil, nil, "", toolError(codeNoOrder, "there is no active order to place", nil)
	}
	id, err := strconv.Atoi(s.order.ID)
	if err != nil {
		return nil, nil, "", toolError(codeUpstream, "active order has no numeric id", nil)
	}
	co, err := ah.FetchCheckout(c.ctx, c.c, id)
	if err != nil {
		return nil, nil, "", d.upstream(c, "get checkout overview", err)
	}
	lines := map[int]int{}
	for _, it := range s.items {
		lines[it.ProductID] += it.Quantity
	}
	return s, co, ah.CheckoutFingerprint(co, lines), nil
}

// closed reports whether the order's closing time has passed.
func (d *Deps) closed(co *ah.Checkout) bool {
	t, err := time.Parse(time.RFC3339, co.ClosingTime)
	return err == nil && !d.now().Before(t)
}

func checkoutView(s *cartState, co *ah.Checkout, token string, placed, closed bool) map[string]any {
	v := map[string]any{
		"order_id":       co.OrderID,
		"order_state":    co.State,
		"already_placed": placed,
		"closing_time":   co.ClosingTime,
		"closed":         closed,
		"delivery": map[string]any{
			"method": co.DeliveryMethod, "date": co.DeliveryDate, "slot": co.DeliverySlot, "shopping_type": co.ShoppingType,
		},
		"payment_method":             ah.PayAtDelivery,
		"preselected_payment_method": co.PaymentMethod,
		"currency":                   "EUR",
		"items":                      util.NonNil(s.items),
		"groceries_quantity":         co.Groceries,
		"totals": map[string]float64{
			"groceries":      util.Round2(co.BasketPrice),
			"bonus_discount": util.Round2(co.BonusDiscount),
			"additional":     util.Round2(co.Additional),
			"total":          util.Round2(co.TotalPrice),
			"to_pay":         util.Round2(co.PaymentAmount),
		},
		"additional_items": util.NonNil(co.AdditionalItems),
		"problems":         util.NonNil(co.Errors),
		"out_of_stock":     util.NonNil(co.OutOfStock),
		"over_order_limit": util.NonNil(co.OverLimit),
		"ready":            co.Ready() && !closed && !placed,
		"preview_token":    token,
	}
	if co.MinimumOrder > 0 {
		v["minimum_order_value"] = map[string]any{"amount": co.MinimumOrder, "deadline": co.MinimumDeadline}
	}
	return v
}

func (d *Deps) checkoutPreviewTool() server.ServerTool {
	tool := mcp.NewTool("ah_checkout_preview",
		mcp.WithDescription("Preview placing the active Albert Heijn order: delivery slot, closing time, items, totals including deposits, the amount to pay at delivery, "+
			"and anything AH says blocks it (validation problems, products out of stock or over the order limit). "+checkoutNote+
			" Returns ready and a preview_token; ah_checkout_confirm places exactly this preview. already_placed=true means the order is placed and unchanged: nothing to confirm."),
		readOnly("Albert Heijn: Checkout Preview"),
	)
	return server.ServerTool{Tool: tool, Handler: func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		c, fail := d.begin(ctx)
		if fail != nil {
			return fail, nil
		}
		s, co, token, fail := d.checkoutState(c)
		if fail != nil {
			return fail, nil
		}
		placed, closed := placedStates[strings.ToUpper(co.State)], d.closed(co)
		v := checkoutView(s, co, token, placed, closed)
		summary := fmt.Sprintf("Order %d (%s), %s %s: €%.2f to pay at delivery.", co.OrderID, co.State, co.DeliveryDate, co.DeliverySlot, co.PaymentAmount)
		switch {
		case placed:
			summary += " Already placed; nothing to confirm."
		case closed:
			summary += " The closing time has passed."
		case !co.Ready():
			summary += " AH reports problems that block placing it."
		default:
			summary += " Ready to place after the user agrees."
		}
		return ok(summary, v), nil
	}}
}

func (d *Deps) checkoutConfirmTool() server.ServerTool {
	tool := mcp.NewTool("ah_checkout_confirm",
		mcp.WithDescription("Place (submit) the active Albert Heijn order, paid at delivery. This is a real order: it is delivered and paid. "+checkoutNote+
			" Call ah_checkout_preview first, show the preview to the user, and call this only after they agree, with its preview_token and confirm=\"yes\". "+
			"If anything changed since the preview (items, quantities, amount, closing time) it refuses with confirm_required and a new preview. "+
			"Never call it twice for one agreement; if the result is unclear, check with ah_checkout_preview or ah_get_orders before trying again."),
		mcp.WithString("preview_token", mcp.Required(), mcp.Description("The preview_token from ah_checkout_preview that the user agreed to.")),
		confirmParam(`Must be "yes", and only after the user agreed to the preview.`),
		annotations("Albert Heijn: Place Order", false, true, false),
	)
	return server.ServerTool{Tool: tool, Handler: func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			PreviewToken string `json:"preview_token"`
			Confirm      string `json:"confirm"`
		}
		if fail := bind(req, &args); fail != nil {
			return fail, nil
		}
		if strings.TrimSpace(args.PreviewToken) == "" {
			return invalid("preview_token is required: call ah_checkout_preview first"), nil
		}
		c, fail := d.begin(ctx)
		if fail != nil {
			return fail, nil
		}
		s, co, token, fail := d.checkoutState(c)
		if fail != nil {
			return fail, nil
		}
		placed, closed := placedStates[strings.ToUpper(co.State)], d.closed(co)
		preview := checkoutView(s, co, token, placed, closed)
		switch {
		case placed:
			return ok(fmt.Sprintf("Order %d is already placed (%s) and unchanged; nothing to confirm.", co.OrderID, co.State), preview), nil
		case closed:
			return toolError(codeInvalid, "the closing time of this order has passed; it can no longer be placed or changed", map[string]any{"preview": preview}), nil
		case args.PreviewToken != token:
			return toolError(codeConfirm, "the order changed since the preview; show this new preview to the user and ask again",
				map[string]any{"preview": preview}), nil
		case !co.Ready():
			return toolError(codeInvalid, "Albert Heijn reports problems that block placing this order; fix them first (see preview)",
				map[string]any{"preview": preview}), nil
		case !strings.EqualFold(args.Confirm, "yes"):
			return toolError(codeConfirm, `placing an order needs confirm="yes" after the user agreed to the preview`,
				map[string]any{"preview": preview}), nil
		}
		if co.LastChange == "" {
			return toolError(codeUpstream, "Albert Heijn did not say when the order was last changed, which placing needs; place it in the AH app",
				map[string]any{"preview": preview}), nil
		}
		res, err := ah.ConfirmOrder(c.ctx, c.c, co.OrderID, co.LastChange)
		d.afterCartMutation(c)
		if err != nil {
			fail := d.upstream(c, "place order", err)
			return toolError(codeUpstream, "placing the order failed or its result is unknown; check with ah_checkout_preview or ah_get_orders before trying again",
				map[string]any{"upstream": fail.StructuredContent}), nil
		}
		out := map[string]any{
			"order_id": co.OrderID, "placed": res.Placed(), "status": res.Status, "order_state": res.OrderState,
			"payment_method": ah.PayAtDelivery, "to_pay": util.Round2(co.PaymentAmount),
			"delivery": preview["delivery"], "problems": util.NonNil(res.Errors),
			"out_of_stock": util.NonNil(res.OutOfStock), "over_order_limit": util.NonNil(res.OverLimit),
		}
		if res.PaymentAction != "" {
			out["payment_action"] = res.PaymentAction
			return toolError(codeUpstream, "Albert Heijn asks for a payment step this server does not do; finish the order in the AH app", out), nil
		}
		if !res.Placed() {
			msg := "Albert Heijn did not place the order"
			if res.ErrorMessage != "" {
				msg += ": " + res.ErrorMessage
			}
			return toolError(codeUpstream, msg, out), nil
		}
		return ok(fmt.Sprintf("Order %d placed: delivery %s %s, €%.2f to pay at delivery.", co.OrderID, co.DeliveryDate, co.DeliverySlot, co.PaymentAmount), out), nil
	}}
}
