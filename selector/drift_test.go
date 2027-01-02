package selector

import "testing"

func TestInspectDrift_ScalarItemItemsAndSubItems(t *testing.T) {
	t.Parallel()
	docs := []SelectorDoc{
		{
			SchemaHash:    "hash-v3",
			Domain:        "shop.example",
			EngineVersion: 3,
			Fields: map[string]FieldSelector{
				"title": {Type: "css", Expr: "h1", NullRate: 0.05},
				"price": {Type: "css", Expr: ".price", NullRate: 0.15}, // exact warn boundary
			},
			Item: &ItemSelector{
				Container: ".card",
				Fields: map[string]FieldSelector{
					"items.name": {Type: "css", Expr: ".name", NullRate: 0.29},
				},
			},
		},
		{
			SchemaHash:    "hash-v4",
			Domain:        "shop.example",
			EngineVersion: 4,
			Items: map[string]*ItemSelector{
				"products": {
					Container: ".product",
					Fields: map[string]FieldSelector{
						"products.title": {Type: "css", Expr: ".t", NullRate: 0.02},
					},
					SubItems: map[string]*ItemSelector{
						"variants": {
							Container: ".variant",
							Fields: map[string]FieldSelector{
								"products.variants.sku": {Type: "css", Expr: ".sku", NullRate: 0.30}, // exact crit boundary
							},
						},
					},
				},
			},
		},
	}

	got := InspectDrift(docs, DriftWarnThreshold, DriftCriticalThreshold)
	if got.MaxNullRate != 0.30 {
		t.Errorf("MaxNullRate = %.2f, want 0.30", got.MaxNullRate)
	}
	if len(got.DriftingFields) != 1 {
		t.Fatalf("DriftingFields = %+v, want 1", got.DriftingFields)
	}
	if f := got.DriftingFields[0]; f.Field != "products.variants.sku" || f.SchemaHash != "hash-v4" || f.Severity != "critical" {
		t.Errorf("DriftingFields[0] = %+v, want non-double-prefixed products.variants.sku critical", f)
	}
	if len(got.WarningFields) != 2 {
		t.Fatalf("WarningFields = %+v, want 2", got.WarningFields)
	}
	if got.WarningFields[0].Field != "items.name" || got.WarningFields[0].NullRate != 0.29 {
		t.Errorf("WarningFields[0] = %+v, want items.name 0.29", got.WarningFields[0])
	}
	if got.WarningFields[1].Field != "price" || got.WarningFields[1].NullRate != 0.15 {
		t.Errorf("WarningFields[1] = %+v, want price 0.15", got.WarningFields[1])
	}
}
