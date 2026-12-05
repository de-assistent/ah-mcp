// Copyright (C) Igor Fedorov and contributors
// SPDX-License-Identifier: AGPL-3.0-or-later

package ah

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/fedorov-xyz/ah-mcp/internal/util"
)

// Recipes: the member's saved recipes (the heart in the app), own recipes
// (created in the app or imported from a website, "Eigen recept"), Allerhande
// search and details, and AH's product suggestions for a recipe's ingredients.
// Read only: nothing here creates, changes or deletes a recipe.
//
// The field and argument names passed AH's GraphQL validation on 2026-12-05
// (sent with a missing required argument, so never run). recipeSearch's
// argument (query: RecipeSearchParams with searchText, size, start) and
// preparation.steps as a list of texts follow helmerzNL/MealieShopper (no code
// copied).
//
// UNVERIFIED: run on real data. In particular how own recipes show up in the
// collection: list items carry {id, type}, and the enum's values are not
// published. An own recipe is a type containing "MEMBER", or a listed id
// without an Allerhande summary that recipeMemberRecipe knows. The first live
// try (2026-12-05) failed with "Subgraph errors redacted": queries here keep
// AH's partial data and report the failing paths (graphQLPartial), and each
// detail query falls back to a smaller one.

// RecipeKind says which kind of recipe an id belongs to: the two have
// separate id spaces and separate queries.
type RecipeKind string

const (
	RecipeOwn        RecipeKind = "own"
	RecipeAllerhande RecipeKind = "allerhande"
)

// RecipeRef is a recipe in a list (saved recipes, search results).
type RecipeRef struct {
	Kind     RecipeKind `json:"kind"`
	ID       int        `json:"id"`
	Title    string     `json:"title,omitempty"`
	Servings int        `json:"servings,omitempty"`
	Minutes  int        `json:"minutes,omitempty"`
}

// RecipeCategory is a category of the member's recipe collection.
type RecipeCategory struct {
	ID        int         `json:"id"`
	Name      string      `json:"name"`
	IsDefault bool        `json:"is_default"`
	Recipes   []RecipeRef `json:"recipes"`
}

// Recipe is a recipe with its ingredients and preparation.
type Recipe struct {
	Kind        RecipeKind `json:"kind"`
	ID          int        `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Servings    int        `json:"servings,omitempty"`
	Minutes     int        `json:"minutes,omitempty"`
	Ingredients []string   `json:"ingredients"`
	Steps       []string   `json:"steps"`
	// Source is the website an own recipe was imported from, if any.
	Source string `json:"source,omitempty"`
	URL    string `json:"url,omitempty"`
}

// RecipeProduct is AH's product suggestion for one ingredient.
type RecipeProduct struct {
	Ingredient string `json:"ingredient"`
	Optional   bool   `json:"optional,omitempty"`
	// Product is nil when AH suggests none for this ingredient.
	Product *RecipeProductChoice `json:"product,omitempty"`
}

// RecipeProductChoice is a suggested product and how many to buy.
type RecipeProductChoice struct {
	ProductID int     `json:"product_id"`
	Title     string  `json:"title"`
	UnitSize  string  `json:"unit_size,omitempty"`
	Price     float64 `json:"price,omitempty"`
	Quantity  int     `json:"quantity"`
	Orderable bool    `json:"orderable"`
}

type recipeTime struct {
	Cook int `json:"cook"`
	Oven int `json:"oven"`
	Wait int `json:"wait"`
}

func (t *recipeTime) minutes() int {
	if t == nil {
		return 0
	}
	return t.Cook + t.Oven + t.Wait
}

type servingNumber struct {
	Number int `json:"number"`
}

func (s *servingNumber) number() int {
	if s == nil {
		return 0
	}
	return s.Number
}

const savedRecipesQuery = `query MCPSavedRecipes {
  recipeCollectionCategories {
    id
    name
    isDefault
    list { id type }
    recipes { id title time { cook oven wait } serving { number } }
  }
}`

// maxOwnTitles caps how many own recipes get their title looked up.
const maxOwnTitles = 50

// SavedRecipes returns the member's recipe collection per category, with the
// titles of own recipes looked up in one request, and the distinct list item
// types AH used (enum values, for the log).
func SavedRecipes(ctx context.Context, c GraphQLDoer) ([]RecipeCategory, []string, error) {
	var resp struct {
		Categories []struct {
			ID        int    `json:"id"`
			Name      string `json:"name"`
			IsDefault bool   `json:"isDefault"`
			List      []struct {
				ID   int    `json:"id"`
				Type string `json:"type"`
			} `json:"list"`
			Recipes []struct {
				ID      int            `json:"id"`
				Title   string         `json:"title"`
				Time    *recipeTime    `json:"time"`
				Serving *servingNumber `json:"serving"`
			} `json:"recipes"`
		} `json:"recipeCollectionCategories"`
	}
	if err := graphQLPartial(ctx, c, savedRecipesQuery, nil, &resp); err != nil && len(resp.Categories) == 0 {
		return nil, nil, fmt.Errorf("saved recipes: %w", err)
	}
	var lookup []int
	seenLookup := map[int]bool{}
	ask := func(id int) {
		if !seenLookup[id] {
			seenLookup[id] = true
			lookup = append(lookup, id)
		}
	}
	var types []string
	seenType := map[string]bool{}
	out := make([]RecipeCategory, 0, len(resp.Categories))
	for _, cat := range resp.Categories {
		summaries := map[int]RecipeRef{}
		for _, r := range cat.Recipes {
			summaries[r.ID] = RecipeRef{Kind: RecipeAllerhande, ID: r.ID, Title: r.Title, Servings: r.Serving.number(), Minutes: r.Time.minutes()}
		}
		rc := RecipeCategory{ID: cat.ID, Name: cat.Name, IsDefault: cat.IsDefault, Recipes: []RecipeRef{}}
		listed := map[int]bool{}
		for _, it := range cat.List {
			if !seenType[it.Type] {
				seenType[it.Type] = true
				types = append(types, it.Type)
			}
			if isOwnRecipeType(it.Type) {
				rc.Recipes = append(rc.Recipes, RecipeRef{Kind: RecipeOwn, ID: it.ID})
				ask(it.ID)
				continue
			}
			listed[it.ID] = true
			if s, ok := summaries[it.ID]; ok && s.Title != "" {
				rc.Recipes = append(rc.Recipes, s)
			} else {
				// Not an Allerhande recipe AH summarised: perhaps an own
				// recipe under a type we do not know.
				rc.Recipes = append(rc.Recipes, RecipeRef{Kind: RecipeAllerhande, ID: it.ID})
				ask(it.ID)
			}
		}
		// Summaries the list did not mention (if AH ever leaves list empty).
		for _, r := range cat.Recipes {
			if !listed[r.ID] {
				rc.Recipes = append(rc.Recipes, summaries[r.ID])
			}
		}
		out = append(out, rc)
	}
	titles, err := ownRecipeTitles(ctx, c, lookup)
	if err != nil {
		return nil, nil, err
	}
	for i := range out {
		for j := range out[i].Recipes {
			r := &out[i].Recipes[j]
			if t, ok := titles[r.ID]; ok && (r.Kind == RecipeOwn || r.Title == "") {
				*r = t
			}
		}
	}
	return out, types, nil
}

func isOwnRecipeType(t string) bool {
	return strings.Contains(strings.ToUpper(t), "MEMBER")
}

// ownRecipeTitles looks up the titles of own recipes in one request, one
// aliased field per id (ids are integers, so the query cannot be injected).
func ownRecipeTitles(ctx context.Context, c GraphQLDoer, ids []int) (map[int]RecipeRef, error) {
	out := map[int]RecipeRef{}
	if len(ids) == 0 {
		return out, nil
	}
	if len(ids) > maxOwnTitles {
		ids = ids[:maxOwnTitles]
	}
	var b strings.Builder
	b.WriteString("query MCPMemberRecipeTitles {\n")
	for i, id := range ids {
		fmt.Fprintf(&b, "  m%d: recipeMemberRecipe(id: %d) { id title servings { number } time { cook oven wait } }\n", i, id)
	}
	b.WriteString("}")
	var resp map[string]*struct {
		ID       int            `json:"id"`
		Title    string         `json:"title"`
		Servings *servingNumber `json:"servings"`
		Time     *recipeTime    `json:"time"`
	}
	// An id that is no own recipe may fail on its own alias: keep the rest.
	var ge *GraphQLError
	if err := graphQLPartial(ctx, c, b.String(), nil, &resp); err != nil && !errors.As(err, &ge) {
		return nil, fmt.Errorf("own recipe titles: %w", err)
	}
	for _, r := range resp {
		if r != nil && r.ID != 0 {
			out[r.ID] = RecipeRef{Kind: RecipeOwn, ID: r.ID, Title: r.Title, Servings: r.Servings.number(), Minutes: r.Time.minutes()}
		}
	}
	return out, nil
}

const recipeSearchQuery = `query MCPRecipeSearch($query: RecipeSearchParams!) {
  recipeSearch(query: $query) {
    page { total hasNextPage }
    result { id title time { cook oven wait } serving { number } }
  }
}`

// SearchRecipes searches Allerhande recipes. It returns the matches and the
// total number AH reports.
func SearchRecipes(ctx context.Context, c GraphQLDoer, text string, limit int) ([]RecipeRef, int, error) {
	var resp struct {
		R struct {
			Page struct {
				Total int `json:"total"`
			} `json:"page"`
			Result []struct {
				ID      int            `json:"id"`
				Title   string         `json:"title"`
				Time    *recipeTime    `json:"time"`
				Serving *servingNumber `json:"serving"`
			} `json:"result"`
		} `json:"recipeSearch"`
	}
	vars := map[string]any{"query": map[string]any{"searchText": text, "size": limit, "start": 0}}
	if err := c.DoGraphQL(ctx, recipeSearchQuery, vars, &resp); err != nil {
		return nil, 0, fmt.Errorf("search recipes: %w", err)
	}
	out := make([]RecipeRef, 0, len(resp.R.Result))
	for _, r := range resp.R.Result {
		out = append(out, RecipeRef{Kind: RecipeAllerhande, ID: r.ID, Title: r.Title, Servings: r.Serving.number(), Minutes: r.Time.minutes()})
	}
	return out, resp.R.Page.Total, nil
}

const memberRecipeQuery = `query MCPMemberRecipe($id: Int!) {
  recipeMemberRecipe(id: $id) {
    id
    title
    description
    ingredients { text }
    preparation { steps summary }
    servings { number }
    time { cook oven wait }
    author { origin { type hostName url } }
  }
}`

// memberRecipeSmallQuery is the fallback when the full query fails: only
// what is needed to shop the recipe.
const memberRecipeSmallQuery = `query MCPMemberRecipeSmall($id: Int!) {
  recipeMemberRecipe(id: $id) {
    id
    title
    ingredients { text }
    servings { number }
  }
}`

const allerhandeRecipeQuery = `query MCPRecipe($id: Int!) {
  recipe(id: $id) {
    id
    title
    description
    cookTime
    ovenTime
    waitTime
    href
    servings { number }
    ingredients { text }
    preparation { steps summary }
  }
}`

const allerhandeRecipeSmallQuery = `query MCPRecipeSmall($id: Int!) {
  recipe(id: $id) {
    id
    title
    servings { number }
    ingredients { text }
  }
}`

type ingredientText struct {
	Text string `json:"text"`
}

type preparation struct {
	Steps   json.RawMessage `json:"steps"`
	Summary json.RawMessage `json:"summary"`
}

// texts reads a list of strings, or a list of {text} objects, or one string.
func texts(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return []string{strings.TrimSpace(s)}
		}
		return nil
	}
	var out []string
	for _, item := range list {
		var s string
		if json.Unmarshal(item, &s) != nil {
			var obj ingredientText
			if json.Unmarshal(item, &obj) != nil {
				continue
			}
			s = obj.Text
		}
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p *preparation) steps() []string {
	if p == nil {
		return []string{}
	}
	if s := texts(p.Steps); len(s) > 0 {
		return s
	}
	if s := texts(p.Summary); len(s) > 0 {
		return s
	}
	return []string{}
}

func ingredientTexts(in []ingredientText) []string {
	out := []string{}
	for _, i := range in {
		if t := strings.TrimSpace(i.Text); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ErrRecipeNotFound: AH returned no recipe for the id.
var ErrRecipeNotFound = fmt.Errorf("ah: recipe not found")

// GetRecipe returns an own or an Allerhande recipe. A field that fails is
// left out when AH still returns the recipe; when the whole recipe fails, a
// smaller query is tried before giving up with the first error.
func GetRecipe(ctx context.Context, c GraphQLDoer, kind RecipeKind, id int) (*Recipe, error) {
	get, full, small := getAllerhandeRecipe, allerhandeRecipeQuery, allerhandeRecipeSmallQuery
	if kind == RecipeOwn {
		get, full, small = getOwnRecipe, memberRecipeQuery, memberRecipeSmallQuery
	}
	r, err := get(ctx, c, full, id)
	if err == nil || errors.Is(err, ErrRecipeNotFound) {
		return r, err
	}
	if r2, err2 := get(ctx, c, small, id); err2 == nil {
		return r2, nil
	}
	return nil, fmt.Errorf("%s recipe: %w", kind, err)
}

func getOwnRecipe(ctx context.Context, c GraphQLDoer, query string, id int) (*Recipe, error) {
	var resp struct {
		R *struct {
			ID          int              `json:"id"`
			Title       string           `json:"title"`
			Description string           `json:"description"`
			Ingredients []ingredientText `json:"ingredients"`
			Preparation *preparation     `json:"preparation"`
			Servings    *servingNumber   `json:"servings"`
			Time        *recipeTime      `json:"time"`
			Author      *struct {
				Origin *struct {
					HostName string `json:"hostName"`
					URL      string `json:"url"`
				} `json:"origin"`
			} `json:"author"`
		} `json:"recipeMemberRecipe"`
	}
	err := graphQLPartial(ctx, c, query, map[string]any{"id": id}, &resp)
	r := resp.R
	if r == nil || r.ID == 0 {
		if err != nil {
			return nil, err
		}
		return nil, ErrRecipeNotFound
	}
	out := &Recipe{Kind: RecipeOwn, ID: r.ID, Title: r.Title, Description: strings.TrimSpace(r.Description),
		Servings: r.Servings.number(), Minutes: r.Time.minutes(), Ingredients: ingredientTexts(r.Ingredients), Steps: r.Preparation.steps()}
	if r.Author != nil && r.Author.Origin != nil {
		out.Source, out.URL = r.Author.Origin.HostName, r.Author.Origin.URL
	}
	return out, nil
}

func getAllerhandeRecipe(ctx context.Context, c GraphQLDoer, query string, id int) (*Recipe, error) {
	var resp struct {
		R *struct {
			ID          int              `json:"id"`
			Title       string           `json:"title"`
			Description string           `json:"description"`
			CookTime    int              `json:"cookTime"`
			OvenTime    int              `json:"ovenTime"`
			WaitTime    int              `json:"waitTime"`
			Href        string           `json:"href"`
			Servings    *servingNumber   `json:"servings"`
			Ingredients []ingredientText `json:"ingredients"`
			Preparation *preparation     `json:"preparation"`
		} `json:"recipe"`
	}
	err := graphQLPartial(ctx, c, query, map[string]any{"id": id}, &resp)
	r := resp.R
	if r == nil || r.ID == 0 {
		if err != nil {
			return nil, err
		}
		return nil, ErrRecipeNotFound
	}
	url := r.Href
	if strings.HasPrefix(url, "/") {
		url = "https://www.ah.nl" + url
	}
	return &Recipe{Kind: RecipeAllerhande, ID: r.ID, Title: r.Title, Description: strings.TrimSpace(r.Description),
		Servings: r.Servings.number(), Minutes: r.CookTime + r.OvenTime + r.WaitTime, URL: url,
		Ingredients: ingredientTexts(r.Ingredients), Steps: r.Preparation.steps()}, nil
}

const suggestionFields = `index
    optional
    ingredient { completeText rawIngredientText name quantityFloat quantityUnit }
    productSuggestion {
      quantity
      product { id title salesUnitSize priceV2 { now { amount } } availability { isOrderable } }
    }`

const memberRecipeProductsQuery = `query MCPMemberRecipeProducts($options: MemberRecipeProductSuggestionsInput!) {
  memberRecipeProductSuggestions(options: $options) {
    ` + suggestionFields + `
  }
}`

const recipeProductsQuery = `query MCPRecipeProducts($options: RecipeProductSuggestionV2Input!) {
  recipeProductSuggestionsV2(options: $options) {
    ` + suggestionFields + `
  }
}`

type suggestion struct {
	Index      int  `json:"index"`
	Optional   bool `json:"optional"`
	Ingredient *struct {
		CompleteText      string  `json:"completeText"`
		RawIngredientText string  `json:"rawIngredientText"`
		Name              string  `json:"name"`
		QuantityFloat     float64 `json:"quantityFloat"`
		QuantityUnit      string  `json:"quantityUnit"`
	} `json:"ingredient"`
	ProductSuggestion *struct {
		Quantity float64 `json:"quantity"`
		Product  *struct {
			ID            int    `json:"id"`
			Title         string `json:"title"`
			SalesUnitSize string `json:"salesUnitSize"`
			PriceV2       *struct {
				Now *struct {
					Amount float64 `json:"amount"`
				} `json:"now"`
			} `json:"priceV2"`
			Availability *struct {
				IsOrderable bool `json:"isOrderable"`
			} `json:"availability"`
		} `json:"product"`
	} `json:"productSuggestion"`
}

// RecipeProducts returns AH's product suggestion per ingredient. servings
// (Allerhande only; 0 = the recipe's own) scales the suggestion.
func RecipeProducts(ctx context.Context, c GraphQLDoer, kind RecipeKind, id, servings int) ([]RecipeProduct, error) {
	options := map[string]any{"recipeId": id}
	query, field := recipeProductsQuery, "recipeProductSuggestionsV2"
	if kind == RecipeOwn {
		query, field = memberRecipeProductsQuery, "memberRecipeProductSuggestions"
	} else if servings > 0 {
		options["numberOfServings"] = servings
	}
	var resp map[string][]suggestion
	err := graphQLPartial(ctx, c, query, map[string]any{"options": options}, &resp)
	list := resp[field]
	if err != nil && len(list) == 0 {
		return nil, fmt.Errorf("%s recipe products: %w", kind, err)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Index < list[j].Index })
	out := make([]RecipeProduct, 0, len(list))
	for _, s := range list {
		rp := RecipeProduct{Optional: s.Optional}
		if in := s.Ingredient; in != nil {
			rp.Ingredient = strings.TrimSpace(util.Or(util.Or(strings.TrimSpace(in.CompleteText), strings.TrimSpace(in.RawIngredientText)), in.Name))
		}
		if ps := s.ProductSuggestion; ps != nil && ps.Product != nil && ps.Product.ID != 0 {
			p := ps.Product
			qty := int(ps.Quantity + 0.999)
			if qty < 1 {
				qty = 1
			}
			choice := &RecipeProductChoice{ProductID: p.ID, Title: p.Title, UnitSize: p.SalesUnitSize, Quantity: qty,
				Orderable: p.Availability == nil || p.Availability.IsOrderable}
			if p.PriceV2 != nil && p.PriceV2.Now != nil {
				choice.Price = p.PriceV2.Now.Amount
			}
			rp.Product = choice
		}
		out = append(out, rp)
	}
	return out, nil
}
