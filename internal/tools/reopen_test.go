package tools

import (
	"strings"
	"testing"
)

// The delivery-bundle order is placed and not the cart: the cart says so
// instead of "no order".
func TestCartShowsAPlacedOrder(t *testing.T) {
	h := newHarness(t)
	h.fake.SetPlacedOrder(map[int]int{100001: 3})
	v := h.ok("ah_get_cart", nil)
	if v["mode"] != modeList || len(list(v["placed_orders"])) != 1 || !strings.Contains(v["note"].(string), "ah_reopen_order") {
		t.Fatalf("cart = %v", v)
	}
	po := list(v["placed_orders"])[0].(map[string]any)
	if po["order_id"] != 7777.0 || po["modifiable"] != true {
		t.Fatalf("placed order = %v", po)
	}
	// Adding to the list says it did not reach the order.
	add := h.ok("ah_add_to_shopping_list", map[string]any{"items": []any{map[string]any{"product_id": 200002}}})
	if add["placed_orders"] == nil {
		t.Fatalf("add = %v", add)
	}
	if h.fake.Order()[200002] != 0 {
		t.Fatal("added to the placed order without reopening it")
	}
	upd := h.ok("ah_update_cart_item", map[string]any{"product_id": 100001, "quantity": 4})
	if upd["placed_orders"] == nil || h.fake.Order()[100001] != 3 {
		t.Fatalf("update = %v, order %v", upd, h.fake.Order())
	}
}

// Reopen, change the milk from 3 to 4, place it again: the order the user
// asked about in the household chat.
func TestReopenEditAndPlaceAgain(t *testing.T) {
	h := newHarness(t)
	h.fake.SetPlacedOrder(map[int]int{100001: 3, 200001: 1})

	v := h.ok("ah_reopen_order", nil)
	if v["mode"] != modeOrder || v["order_status"] != "scheduled" || h.fake.State() != "REOPENED" || h.fake.Ops("order_reopen") != 1 {
		t.Fatalf("reopen = %v, state %s", v, h.fake.State())
	}
	// Reopening again is harmless and does not call AH.
	if again := h.ok("ah_reopen_order", nil); again["mode"] != modeOrder || h.fake.Ops("order_reopen") != 1 {
		t.Fatalf("second reopen = %v", again)
	}

	// A placed order's edit still needs confirm.
	h.fails("ah_update_cart_item", map[string]any{"product_id": 100001, "quantity": 4}, codeConfirm)
	h.ok("ah_update_cart_item", map[string]any{"product_id": 100001, "quantity": 4, "confirm": "yes"})
	if h.fake.Order()[100001] != 4 {
		t.Fatalf("order = %v", h.fake.Order())
	}

	token := h.ok("ah_checkout_preview", nil)["preview_token"]
	placed := h.ok("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"})
	if placed["placed"] != true || h.fake.State() != "PLACED" || h.fake.Order()[100001] != 4 {
		t.Fatalf("confirm = %v, state %s", placed, h.fake.State())
	}
}

func TestRevertDropsTheChanges(t *testing.T) {
	h := newHarness(t)
	h.fake.SetPlacedOrder(map[int]int{100001: 3})
	h.fails("ah_revert_order", map[string]any{"confirm": "yes"}, codeNoOrder)

	h.ok("ah_reopen_order", map[string]any{"order_id": 7777})
	h.ok("ah_update_cart_item", map[string]any{"product_id": 100001, "quantity": 5, "confirm": "yes"})

	pre := h.fails("ah_revert_order", nil, codeConfirm)
	if pre["preview"] == nil || h.fake.Ops("order_revert") != 0 {
		t.Fatalf("revert without confirm = %v", pre)
	}
	v := h.ok("ah_revert_order", map[string]any{"confirm": "yes"})
	if v["order_id"] != 7777.0 || h.fake.State() != "PLACED" || h.fake.Order()[100001] != 3 {
		t.Fatalf("revert = %v, state %s, order %v", v, h.fake.State(), h.fake.Order())
	}
}

func TestReopenRefusals(t *testing.T) {
	h := newHarness(t)
	h.fails("ah_reopen_order", nil, codeNoOrder) // nothing placed

	h.fake.SetPlacedOrder(map[int]int{100001: 1})
	h.fails("ah_reopen_order", map[string]any{"order_id": 1234}, codeNotFound)

	h.fake.ReopenRefused = true
	v := h.fails("ah_reopen_order", nil, codeUpstream)
	if strings.Contains(v["message"].(string), "Test User") {
		t.Fatal("AH's error message (personal data) was passed on")
	}
	if h.fake.State() != "PLACED" {
		t.Fatalf("state = %s", h.fake.State())
	}
}

// Henk may only use tools that are not destructive: reopening is one of
// them, dropping changes is not.
func TestReopenAnnotations(t *testing.T) {
	h := newHarness(t)
	if r := h.tool("ah_reopen_order").Annotations; *r.DestructiveHint || *r.ReadOnlyHint || !*r.IdempotentHint {
		t.Fatalf("reopen annotations = %+v", r)
	}
	if r := h.tool("ah_revert_order").Annotations; !*r.DestructiveHint {
		t.Fatalf("revert annotations = %+v", r)
	}
}
