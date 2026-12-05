// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"testing"

	"github.com/fedorov-xyz/ah-mcp/internal/testutil/fakeah"
)

func TestSavedRecipesIncludeOwnRecipes(t *testing.T) {
	h := newHarness(t)
	v := h.ok("ah_saved_recipes", nil)
	if v["count"] != 2.0 {
		t.Fatalf("saved recipes = %v", v)
	}
	cats := list(v["categories"])
	fav := cats[0].(map[string]any)
	recipes := list(fav["recipes"])
	own := recipes[0].(map[string]any)
	if own["kind"] != "own" || own["id"] != float64(fakeah.OwnRecipeID) || own["title"] != "Rode kool-ovenschotel" || own["minutes"] != 40.0 {
		t.Fatalf("own recipe = %v", own)
	}
	ah := recipes[1].(map[string]any)
	if ah["kind"] != "allerhande" || ah["title"] != "Stamppot boerenkool" || ah["servings"] != 4.0 {
		t.Fatalf("allerhande recipe = %v", ah)
	}
	if h.fake.Ops("recipes_titles") != 1 {
		t.Fatalf("own titles looked up %d times, want 1", h.fake.Ops("recipes_titles"))
	}

	// The title filter ignores case and drops empty categories.
	f := h.ok("ah_saved_recipes", map[string]any{"query": "rode KOOL"})
	if f["count"] != 1.0 || len(list(f["categories"])) != 1 {
		t.Fatalf("filtered = %v", f)
	}
	none := h.ok("ah_saved_recipes", map[string]any{"query": "lasagne"})
	if none["count"] != 0.0 || none["note"] == recipeNote {
		t.Fatalf("no match = %v", none)
	}
}

func TestSearchRecipes(t *testing.T) {
	h := newHarness(t)
	v := h.ok("ah_search_recipes", map[string]any{"query": "boerenkool", "limit": 5})
	r := list(v["recipes"])
	if len(r) != 1 || r[0].(map[string]any)["kind"] != "allerhande" || v["truncated"] != false {
		t.Fatalf("search = %v", v)
	}
	h.fails("ah_search_recipes", map[string]any{"query": "  "}, codeInvalid)
}

func TestGetRecipe(t *testing.T) {
	h := newHarness(t)
	own := h.ok("ah_get_recipe", map[string]any{"id": fakeah.OwnRecipeID, "kind": "own"})["recipe"].(map[string]any)
	if own["title"] != "Rode kool-ovenschotel" || len(list(own["ingredients"])) != 4 || len(list(own["steps"])) != 3 ||
		own["source"] != "www.example.nl" || own["servings"] != 4.0 {
		t.Fatalf("own recipe = %v", own)
	}
	ah := h.ok("ah_get_recipe", map[string]any{"id": fakeah.AllerhandeRecipeID, "kind": "allerhande"})["recipe"].(map[string]any)
	if ah["url"] != "https://www.ah.nl/allerhande/recept/R-R9001/stamppot-boerenkool" || len(list(ah["ingredients"])) != 2 {
		t.Fatalf("allerhande recipe = %v", ah)
	}
	// Ids of one kind are not found as the other.
	h.fails("ah_get_recipe", map[string]any{"id": fakeah.OwnRecipeID, "kind": "allerhande"}, codeNotFound)
	h.fails("ah_get_recipe", map[string]any{"id": fakeah.OwnRecipeID, "kind": "smulweb"}, codeInvalid)
	h.fails("ah_get_recipe", map[string]any{"id": 0, "kind": "own"}, codeInvalid)
}

func TestRecipeProducts(t *testing.T) {
	h := newHarness(t)
	v := h.ok("ah_recipe_products", map[string]any{"id": fakeah.OwnRecipeID, "kind": "own"})
	ings := list(v["ingredients"])
	if len(ings) != 4 || ings[0].(map[string]any)["ingredient"] != "500 g rode kool" {
		t.Fatalf("ingredients = %v", ings)
	}
	if p := ings[2].(map[string]any); p["product"] != nil {
		t.Fatalf("appels should have no product: %v", p)
	}
	// Suggested, orderable, not optional; 1.2 packs rounds up to 2.
	items := list(v["add_items"])
	if len(items) != 2 {
		t.Fatalf("add_items = %v", items)
	}
	first := items[0].(map[string]any)
	if first["product_id"] != 200001.0 || first["quantity"] != 2.0 {
		t.Fatalf("first item = %v", first)
	}
	if opts := h.fake.LastRecipeProductsVars["options"].(map[string]any); len(opts) != 1 || opts["recipeId"] != float64(fakeah.OwnRecipeID) {
		t.Fatalf("own recipe options = %v", opts)
	}
	// Nothing was added by reading.
	if h.fake.Ops("basket_add") != 0 {
		t.Fatal("ah_recipe_products added to the basket")
	}

	// Allerhande scales by servings; a product that cannot be ordered is not offered for adding.
	a := h.ok("ah_recipe_products", map[string]any{"id": fakeah.AllerhandeRecipeID, "kind": "allerhande", "servings": 6})
	if opts := h.fake.LastRecipeProductsVars["options"].(map[string]any); opts["numberOfServings"] != 6.0 {
		t.Fatalf("allerhande options = %v", opts)
	}
	if _, has := a["add_items"]; has {
		t.Fatalf("unorderable product offered: %v", a["add_items"])
	}
	h.fails("ah_recipe_products", map[string]any{"id": fakeah.OwnRecipeID, "kind": "own", "servings": 99}, codeInvalid)
}
