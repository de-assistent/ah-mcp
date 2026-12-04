// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ah

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// PayAtDelivery is the only payment method this server places orders with:
// the customer pays the driver by card on delivery, so placing the order
// moves no money and needs no redirect to a bank.
const PayAtDelivery = "PAY_AT_DELIVERY"

// paymentChannel is the PaymentChannel the iOS app sends; the website sends
// WEB. Checked on 2026-12-04: the enum accepts IOS (APP and MOBILE do not exist).
const paymentChannel = "IOS"

// Checkout is the state of an order just before it is confirmed.
type Checkout struct {
	OrderID         int
	State           string // e.g. REOPENED, SUBMITTED
	ShoppingType    string
	ClosingTime     string // RFC 3339, UTC
	LastChange      string // order.lastUserChangeTime, sent back as orderLastModified when placing
	DeliveryDate    string
	DeliveryMethod  string
	DeliverySlot    string
	PaymentMethod   string // preselected by AH
	Groceries       int
	BasketPrice     float64
	BonusDiscount   float64
	Additional      float64 // deposits, purchase stamps, fees
	AdditionalItems []CheckoutExtra
	TotalPrice      float64
	PaymentAmount   float64
	MinimumOrder    float64
	MinimumDeadline string
	Errors          []CheckoutProblem
	OutOfStock      []CheckoutShortage
	OverLimit       []CheckoutShortage
}

// CheckoutExtra is an additional receipt line (deposit, stamps, fee).
type CheckoutExtra struct {
	Title  string  `json:"title"`
	Type   string  `json:"type"`
	Amount int     `json:"amount"`
	Price  float64 `json:"price"`
}

// CheckoutProblem is a validation error AH reports for the order.
type CheckoutProblem struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// CheckoutShortage is a product AH cannot deliver in the ordered quantity.
type CheckoutShortage struct {
	ProductID int    `json:"product_id"`
	Name      string `json:"name"`
	Ordered   int    `json:"ordered"`
	Available int    `json:"available"`
}

// Ready reports whether AH sees nothing that blocks confirming.
func (c *Checkout) Ready() bool {
	return len(c.Errors) == 0 && len(c.OutOfStock) == 0 && len(c.OverLimit) == 0
}

// checkoutQuery follows the website's ConfirmOrderData query (seen in a
// browser capture on 2026-12-04), trimmed to what the tools show, with the
// iOS channel. The delivery address is deliberately not requested.
//
// UNVERIFIED: from a www.ah.nl capture (channel WEB) on 2026-12-04; the
// field names exist in the mobile schema, the IOS channel value validates.
const checkoutQuery = `query MCPCheckout($id: Int!, $channel: PaymentChannel!, $paymentMethod: PaymentMethod) {
  order(id: $id) {
    id
    state
    shoppingType
    closingDateTimeStamp
    lastUserChangeTime
    delivery { method date slot }
    checkoutOverview(paymentMethod: $paymentMethod, channel: $channel) {
      preselectedPaymentMethod
      groceriesQuantity
      basketPrice { amount }
      totalBonusDiscount { amount }
      totalAdditionalItems { amount }
      additionalItems { title type amount price { amount } }
      totalPrice { amount }
      paymentAmount { amount }
    }
    submitValidation {
      errors { code message }
      atpError {
        stockLimits { available count product { id title } }
        orderLimits { available count product { id title } }
      }
    }
  }
  orderValueLimits(orderId: $id) {
    minimumOrderValue { amount deadline }
  }
}`

type atpLine struct {
	Available int `json:"available"`
	Count     int `json:"count"`
	Product   struct {
		ID    int    `json:"id"`
		Title string `json:"title"`
	} `json:"product"`
}

type checkoutErrors struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type atpError struct {
	StockLimits []atpLine `json:"stockLimits"`
	OrderLimits []atpLine `json:"orderLimits"`
}

func shortages(lines []atpLine) []CheckoutShortage {
	out := make([]CheckoutShortage, 0, len(lines))
	for _, l := range lines {
		out = append(out, CheckoutShortage{ProductID: l.Product.ID, Name: l.Product.Title, Ordered: l.Count, Available: l.Available})
	}
	return out
}

func problems(errs []checkoutErrors) []CheckoutProblem {
	out := make([]CheckoutProblem, 0, len(errs))
	for _, e := range errs {
		out = append(out, CheckoutProblem{Code: e.Code, Message: e.Message})
	}
	return out
}

// FetchCheckout reads the checkout overview of an order, priced for paying
// at delivery.
func FetchCheckout(ctx context.Context, c GraphQLDoer, orderID int) (*Checkout, error) {
	var resp struct {
		Order *struct {
			ID                   int    `json:"id"`
			State                string `json:"state"`
			ShoppingType         string `json:"shoppingType"`
			ClosingDateTimeStamp string `json:"closingDateTimeStamp"`
			LastUserChangeTime   string `json:"lastUserChangeTime"`
			Delivery             struct {
				Method string `json:"method"`
				Date   string `json:"date"`
				Slot   string `json:"slot"`
			} `json:"delivery"`
			CheckoutOverview *struct {
				PreselectedPaymentMethod string `json:"preselectedPaymentMethod"`
				GroceriesQuantity        int    `json:"groceriesQuantity"`
				BasketPrice              Money  `json:"basketPrice"`
				TotalBonusDiscount       Money  `json:"totalBonusDiscount"`
				TotalAdditionalItems     Money  `json:"totalAdditionalItems"`
				AdditionalItems          []struct {
					Title  string `json:"title"`
					Type   string `json:"type"`
					Amount int    `json:"amount"`
					Price  Money  `json:"price"`
				} `json:"additionalItems"`
				TotalPrice    Money `json:"totalPrice"`
				PaymentAmount Money `json:"paymentAmount"`
			} `json:"checkoutOverview"`
			SubmitValidation *struct {
				Errors   []checkoutErrors `json:"errors"`
				AtpError *atpError        `json:"atpError"`
			} `json:"submitValidation"`
		} `json:"order"`
		OrderValueLimits *struct {
			MinimumOrderValue *struct {
				Amount   float64 `json:"amount"`
				Deadline string  `json:"deadline"`
			} `json:"minimumOrderValue"`
		} `json:"orderValueLimits"`
	}
	vars := map[string]any{"id": orderID, "channel": paymentChannel, "paymentMethod": PayAtDelivery}
	if err := c.DoGraphQL(ctx, checkoutQuery, vars, &resp); err != nil {
		return nil, fmt.Errorf("get checkout overview: %w", err)
	}
	o := resp.Order
	if o == nil || o.CheckoutOverview == nil {
		return nil, fmt.Errorf("get checkout overview: AH returned no overview for order %d", orderID)
	}
	ov := o.CheckoutOverview
	co := &Checkout{
		OrderID: orderID, State: o.State, ShoppingType: o.ShoppingType, ClosingTime: o.ClosingDateTimeStamp,
		LastChange:   o.LastUserChangeTime,
		DeliveryDate: o.Delivery.Date, DeliveryMethod: o.Delivery.Method, DeliverySlot: o.Delivery.Slot,
		PaymentMethod: ov.PreselectedPaymentMethod, Groceries: ov.GroceriesQuantity,
		BasketPrice: ov.BasketPrice.Amount, BonusDiscount: ov.TotalBonusDiscount.Amount,
		Additional: ov.TotalAdditionalItems.Amount, TotalPrice: ov.TotalPrice.Amount, PaymentAmount: ov.PaymentAmount.Amount,
		Errors: []CheckoutProblem{}, OutOfStock: []CheckoutShortage{}, OverLimit: []CheckoutShortage{},
		AdditionalItems: []CheckoutExtra{},
	}
	for _, a := range ov.AdditionalItems {
		co.AdditionalItems = append(co.AdditionalItems, CheckoutExtra{Title: a.Title, Type: a.Type, Amount: a.Amount, Price: a.Price.Amount})
	}
	if v := o.SubmitValidation; v != nil {
		co.Errors = problems(v.Errors)
		if v.AtpError != nil {
			co.OutOfStock = shortages(v.AtpError.StockLimits)
			co.OverLimit = shortages(v.AtpError.OrderLimits)
		}
	}
	if l := resp.OrderValueLimits; l != nil && l.MinimumOrderValue != nil {
		co.MinimumOrder, co.MinimumDeadline = l.MinimumOrderValue.Amount, l.MinimumOrderValue.Deadline
	}
	return co, nil
}

// CheckoutFingerprint binds a confirmation to exactly what was previewed:
// the order, its lines and quantities, the amount to pay and the closing
// time. Any change gives a different value.
func CheckoutFingerprint(co *Checkout, lines map[int]int) string {
	ids := make([]int, 0, len(lines))
	for id := range lines {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var b strings.Builder
	fmt.Fprintf(&b, "v1|%d|%s|%.2f|%s|", co.OrderID, co.ClosingTime, co.PaymentAmount, PayAtDelivery)
	for _, id := range ids {
		b.WriteString(strconv.Itoa(id) + ":" + strconv.Itoa(lines[id]) + ",")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

// ConfirmResult is what AH answers when an order is placed.
type ConfirmResult struct {
	Status       string
	ErrorMessage string
	OrderState   string
	Errors       []CheckoutProblem
	OutOfStock   []CheckoutShortage
	OverLimit    []CheckoutShortage
	// PaymentAction is set when AH asks for a payment step (a redirect or a
	// poll); with pay at delivery it should never be.
	PaymentAction string
}

// confirmMutation places (submits) an order, paid at delivery.
//
// Argument names checkoutConfirmOrderV4(orderId: Int!, orderInfo:
// CheckoutConfirmOrderPayloadV4!) come from a GraphQL validation error on
// 2026-12-04. The orderInfo fields and the selection set passed AH's validation
// on 2026-12-05 (sent without orderId, so never run): orderInfo takes
// channel: PaymentChannel!, orderLastModified: String! and paymentMethod as a
// PaymentMethod enum; purchaseStampsBooklets and paymentMethod { method }
// (what www.ah.nl's server action sends) do not exist here.
//
// UNVERIFIED: that orderLastModified is order.lastUserChangeTime (the only
// change time on Order; www.ah.nl gets its value server-side). If it is not,
// AH refuses the confirm and nothing is placed. The 2026-01 schema dump lists
// payments.paymentStatus, but live AH refuses it ("Cannot query field"), which
// failed every confirm before it ran; do not add it back.
const confirmMutation = `mutation MCPCheckoutConfirm($orderId: Int!, $orderInfo: CheckoutConfirmOrderPayloadV4!) {
  checkoutConfirmOrderV4(orderId: $orderId, orderInfo: $orderInfo) {
    status
    errorMessage
    errors { code message }
    atpError {
      stockLimits { available count product { id title } }
      orderLimits { available count product { id title } }
    }
    data {
      order { id state }
      payments {
        action { __typename }
      }
    }
  }
}`

// ErrNoLastChange: AH did not say when the order last changed, which placing needs.
var ErrNoLastChange = errors.New("AH did not report when the order was last changed")

// ConfirmOrder submits the order with payment at delivery. It is never
// retried by this package; the caller must not call it twice for one
// confirmation.
func ConfirmOrder(ctx context.Context, c GraphQLDoer, orderID int, lastChange string) (*ConfirmResult, error) {
	if lastChange == "" {
		return nil, ErrNoLastChange
	}
	var resp struct {
		R struct {
			Status       string           `json:"status"`
			ErrorMessage string           `json:"errorMessage"`
			Errors       []checkoutErrors `json:"errors"`
			AtpError     *atpError        `json:"atpError"`
			Data         *struct {
				Order *struct {
					State string `json:"state"`
				} `json:"order"`
				Payments []struct {
					Action *struct {
						Typename string `json:"__typename"`
					} `json:"action"`
				} `json:"payments"`
			} `json:"data"`
		} `json:"checkoutConfirmOrderV4"`
	}
	vars := map[string]any{
		"orderId": orderID,
		"orderInfo": map[string]any{
			"channel":           paymentChannel,
			"orderLastModified": lastChange,
			"paymentMethod":     PayAtDelivery,
		},
	}
	if err := c.DoGraphQL(ctx, confirmMutation, vars, &resp); err != nil {
		return nil, fmt.Errorf("confirm order: %w", err)
	}
	r := resp.R
	out := &ConfirmResult{Status: r.Status, ErrorMessage: r.ErrorMessage, Errors: problems(r.Errors),
		OutOfStock: []CheckoutShortage{}, OverLimit: []CheckoutShortage{}}
	if r.AtpError != nil {
		out.OutOfStock = shortages(r.AtpError.StockLimits)
		out.OverLimit = shortages(r.AtpError.OrderLimits)
	}
	if r.Data != nil {
		if r.Data.Order != nil {
			out.OrderState = r.Data.Order.State
		}
		for _, p := range r.Data.Payments {
			if p.Action != nil && p.Action.Typename != "" {
				out.PaymentAction = p.Action.Typename
			}
		}
	}
	return out, nil
}

// Placed reports whether AH accepted the order without asking for more.
func (r *ConfirmResult) Placed() bool {
	return strings.EqualFold(r.Status, "SUCCESS") && len(r.Errors) == 0 && len(r.OutOfStock) == 0 &&
		len(r.OverLimit) == 0 && r.PaymentAction == ""
}
