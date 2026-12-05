// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package fakeah

import (
	"regexp"
	"strconv"
	"strings"
)

// Synthetic recipes: one own recipe (imported from a website) and one
// Allerhande recipe, both saved in the default category.
const (
	OwnRecipeID        = 501
	AllerhandeRecipeID = 9001
)

func savedRecipes(ownType string) []any {
	if ownType == "" {
		ownType = "MEMBER_RECIPE"
	}
	return []any{
		map[string]any{"id": 1, "name": "Favorieten", "isDefault": true,
			"list": []any{
				map[string]any{"id": OwnRecipeID, "type": ownType},
				map[string]any{"id": AllerhandeRecipeID, "type": "RECIPE"},
			},
			"recipes": []any{map[string]any{"id": AllerhandeRecipeID, "title": "Stamppot boerenkool",
				"time": map[string]any{"cook": 30, "oven": 0, "wait": 0}, "serving": map[string]any{"number": 4}}},
		},
		map[string]any{"id": 2, "name": "Toetjes", "isDefault": false, "list": []any{}, "recipes": []any{}},
	}
}

var titleAlias = regexp.MustCompile(`(m\d+): recipeMemberRecipe\(id: (\d+)\)`)

func memberRecipeTitles(q string, failures bool) map[string]any {
	data := map[string]any{}
	var errs []any
	for _, m := range titleAlias.FindAllStringSubmatch(q, -1) {
		id, _ := strconv.Atoi(m[2])
		if id == OwnRecipeID {
			data[m[1]] = map[string]any{"id": id, "title": "Rode kool-ovenschotel",
				"servings": map[string]any{"number": 4}, "time": map[string]any{"cook": 15, "oven": 25, "wait": 0}}
			continue
		}
		data[m[1]] = nil
		if failures {
			errs = append(errs, map[string]any{"message": "Subgraph errors redacted", "path": []any{m[1]}})
		}
	}
	out := map[string]any{"data": data}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	return out
}

// redacted is AH's answer when a subgraph fails: the field is null and the
// message says nothing.
func redacted(field string, path ...any) map[string]any {
	return map[string]any{"data": map[string]any{field: nil},
		"errors": []any{map[string]any{"message": "Subgraph errors redacted", "path": path}}}
}

// recipeAnswer answers a recipe detail query; with RecipeFailures an id
// asked as the wrong kind fails instead of being null.
func (f *Fake) recipeAnswer(field string, recipe any) map[string]any {
	if recipe == nil && f.RecipeFailures {
		return redacted(field, field)
	}
	return map[string]any{"data": map[string]any{field: recipe}}
}

func idOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func memberRecipe(id any, small bool) any {
	if idOf(id) != OwnRecipeID {
		return nil
	}
	if small {
		return map[string]any{"id": OwnRecipeID, "title": "Rode kool-ovenschotel",
			"ingredients": []any{map[string]any{"text": "500 g rode kool"}, map[string]any{"text": "1 kg kruimige aardappelen"},
				map[string]any{"text": "2 appels"}, map[string]any{"text": "paneermeel"}},
			"servings": map[string]any{"number": 4}}
	}
	return map[string]any{"id": OwnRecipeID, "title": "Rode kool-ovenschotel", "description": "Uit de oven.",
		"ingredients": []any{map[string]any{"text": "500 g rode kool"}, map[string]any{"text": "1 kg kruimige aardappelen"},
			map[string]any{"text": "2 appels"}, map[string]any{"text": "paneermeel"}},
		"preparation": map[string]any{"steps": []any{"Kook de aardappelen.", "Stoof de kool met de appel.", "Bak 25 minuten in de oven."}, "summary": nil},
		"servings":    map[string]any{"number": 4},
		"time":        map[string]any{"cook": 15, "oven": 25, "wait": 0},
		"author":      map[string]any{"origin": map[string]any{"type": "IMPORTED", "hostName": "www.example.nl", "url": "https://www.example.nl/rode-kool"}},
	}
}

func allerhandeRecipe(id any) any {
	if idOf(id) != AllerhandeRecipeID {
		return nil
	}
	return map[string]any{"id": AllerhandeRecipeID, "title": "Stamppot boerenkool", "description": "Klassieker.",
		"cookTime": 30, "ovenTime": 0, "waitTime": 0, "href": "/allerhande/recept/R-R9001/stamppot-boerenkool",
		"servings":    map[string]any{"number": 4},
		"ingredients": []any{map[string]any{"text": "1 kg boerenkool"}, map[string]any{"text": "1 rookworst"}},
		"preparation": map[string]any{"steps": []any{"Kook alles.", "Stamp."}, "summary": nil},
	}
}

func recipeSearch(vars map[string]any) map[string]any {
	q, _ := vars["query"].(map[string]any)
	text, _ := q["searchText"].(string)
	result := []any{}
	if strings.Contains(strings.ToLower(text), "boerenkool") {
		result = append(result, map[string]any{"id": AllerhandeRecipeID, "title": "Stamppot boerenkool",
			"time": map[string]any{"cook": 30, "oven": 0, "wait": 0}, "serving": map[string]any{"number": 4}})
	}
	return map[string]any{"data": map[string]any{"recipeSearch": map[string]any{
		"page": map[string]any{"total": len(result), "hasNextPage": false}, "result": result}}}
}

func suggestion(index int, text string, optional bool, productID int, title string, qty float64, orderable bool) map[string]any {
	s := map[string]any{"index": index, "optional": optional,
		"ingredient": map[string]any{"completeText": text, "rawIngredientText": text, "name": text}}
	if productID != 0 {
		s["productSuggestion"] = map[string]any{"quantity": qty, "product": map[string]any{
			"id": productID, "title": title, "salesUnitSize": "1 st",
			"priceV2":      map[string]any{"now": map[string]any{"amount": 1.99}},
			"availability": map[string]any{"isOrderable": orderable}}}
	} else {
		s["productSuggestion"] = nil
	}
	return s
}

func recipeProducts(q string, vars map[string]any) map[string]any {
	opts, _ := vars["options"].(map[string]any)
	id := idOf(opts["recipeId"])
	field, list := "recipeProductSuggestionsV2", []any{}
	if strings.Contains(q, "MCPMemberRecipeProducts") {
		field = "memberRecipeProductSuggestions"
		if id == OwnRecipeID {
			// Out of order on purpose: the adapter sorts by index.
			list = []any{
				suggestion(1, "1 kg kruimige aardappelen", false, 200002, "AH Kruimige aardappelen", 1, true),
				suggestion(0, "500 g rode kool", false, 200001, "AH Rode kool", 1.2, true),
				suggestion(2, "2 appels", false, 0, "", 0, false),
				suggestion(3, "paneermeel", true, 200003, "AH Paneermeel", 1, true),
			}
		}
	} else if id == AllerhandeRecipeID {
		list = []any{suggestion(0, "1 kg boerenkool", false, 200010, "AH Boerenkool", 2, false)}
	}
	return map[string]any{"data": map[string]any{field: list}}
}
