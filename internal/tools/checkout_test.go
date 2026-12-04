package tools

import (
	"testing"
	"time"

	"github.com/fedorov-xyz/ah-mcp/internal/testutil/fakeah"
)

func TestCheckoutPreviewNeedsActiveOrder(t *testing.T) {
	h := newHarness(t)
	h.fails("ah_checkout_preview", nil, codeNoOrder)
	h.fails("ah_checkout_confirm", map[string]any{"preview_token": "x", "confirm": "yes"}, codeNoOrder)
	if h.fake.Ops("checkout_confirm") != 0 {
		t.Fatal("confirm reached AH without an order")
	}
}

func TestCheckoutPreviewShowsOrderAndPaysAtDelivery(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2, 200001: 1})
	v := h.ok("ah_checkout_preview", nil)
	if v["payment_method"] != "PAY_AT_DELIVERY" || v["ready"] != true || v["already_placed"] != false || v["preview_token"] == "" {
		t.Fatalf("preview = %v", v)
	}
	if v["order_state"] != "REOPENED" || len(list(v["items"])) != 2 || len(list(v["additional_items"])) != 1 {
		t.Fatalf("preview contents = %v", v)
	}
	vars := h.fake.LastCheckoutVars
	if vars["channel"] != "IOS" || vars["paymentMethod"] != "PAY_AT_DELIVERY" || vars["id"] != 7777.0 {
		t.Fatalf("checkout vars = %v", vars)
	}
	if _, hasAddress := v["delivery"].(map[string]any)["address"]; hasAddress {
		t.Fatal("preview must not expose the delivery address")
	}
}

func TestCheckoutConfirmPlacesExactlyThePreview(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2})
	token := h.ok("ah_checkout_preview", nil)["preview_token"]

	// Without confirm="yes": a preview, nothing placed.
	h.fails("ah_checkout_confirm", map[string]any{"preview_token": token}, codeConfirm)
	if h.fake.Ops("checkout_confirm") != 0 {
		t.Fatal("confirm reached AH without confirm=yes")
	}

	v := h.ok("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"})
	if v["placed"] != true || v["order_state"] != "SUBMITTED" || v["payment_method"] != "PAY_AT_DELIVERY" {
		t.Fatalf("confirm = %v", v)
	}
	vars := h.fake.LastConfirmVars
	info, _ := vars["orderInfo"].(map[string]any)
	if vars["orderId"] != 7777.0 || info["paymentMethod"] != "PAY_AT_DELIVERY" || info["channel"] != "IOS" ||
		info["orderLastModified"] != fakeah.LastChange || len(info) != 3 {
		t.Fatalf("confirm vars = %v", vars)
	}

	// Placed and unchanged: a second confirm does not call AH again.
	again := h.ok("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"})
	if again["already_placed"] != true || h.fake.Ops("checkout_confirm") != 1 {
		t.Fatalf("second confirm = %v, calls %d", again, h.fake.Ops("checkout_confirm"))
	}
}

func TestCheckoutConfirmRefusesAChangedOrder(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2})
	token := h.ok("ah_checkout_preview", nil)["preview_token"]
	h.ok("ah_update_cart_item", map[string]any{"product_id": 100001, "quantity": 3, "confirm": "yes"})
	v := h.fails("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"}, codeConfirm)
	preview, _ := v["preview"].(map[string]any)
	if preview["preview_token"] == token || preview["preview_token"] == "" {
		t.Fatalf("want a new preview, got %v", v)
	}
	if h.fake.Ops("checkout_confirm") != 0 {
		t.Fatal("a changed order was placed")
	}
}

func TestCheckoutConfirmRefusesWhenAHReportsProblems(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2})
	h.fake.OutOfStock = 100001
	v := h.ok("ah_checkout_preview", nil)
	if v["ready"] != false || len(list(v["out_of_stock"])) != 1 {
		t.Fatalf("preview = %v", v)
	}
	h.fails("ah_checkout_confirm", map[string]any{"preview_token": v["preview_token"], "confirm": "yes"}, codeInvalid)
	if h.fake.Ops("checkout_confirm") != 0 {
		t.Fatal("an order with problems was placed")
	}
}

func TestCheckoutConfirmRefusesAfterClosingTime(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2})
	token := h.ok("ah_checkout_preview", nil)["preview_token"]
	h.d.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	h.fails("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"}, codeInvalid)
	if h.fake.Ops("checkout_confirm") != 0 {
		t.Fatal("an order past its closing time was placed")
	}
}

func TestCheckoutConfirmReportsAHFailure(t *testing.T) {
	h := newHarness(t)
	h.fake.SetActiveOrder(true, map[int]int{100001: 2})
	h.fake.ConfirmFails = true
	token := h.ok("ah_checkout_preview", nil)["preview_token"]
	v := h.fails("ah_checkout_confirm", map[string]any{"preview_token": token, "confirm": "yes"}, codeUpstream)
	if v["placed"] != false {
		t.Fatalf("failure = %v", v)
	}
}
