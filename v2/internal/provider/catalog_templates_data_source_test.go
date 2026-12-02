package provider

import (
	"context"
	"net/url"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/runpod/go-sdk/v2/lib/catalog"
	sdktypes "github.com/runpod/go-sdk/v2/lib/types"
)

func TestFlattenCatalogTemplates(t *testing.T) {
	ctx := context.Background()

	state, diags := flattenCatalogTemplates(ctx, string(catalog.CatalogTemplateSourceVerified), []sdktypes.CatalogTemplate{
		{
			Id:                  "tpl_public",
			Name:                "RunPod PyTorch",
			Image:               "runpod/pytorch:2.8.0",
			Category:            sdktypes.TemplateCategoryNVIDIA,
			Disk:                50,
			Env:                 map[string]string{"JUPYTER_PASSWORD": "changeme"},
			Ports:               []string{"8888/http"},
			Public:              true,
			AllowedCudaVersions: []string{"12.8"},
			StartJupyter:        true,
			Mounts: sdktypes.TemplateMounts{
				Persistent: &sdktypes.PersistentMount{Path: "/workspace", Size: 20},
			},
		},
		{
			Id:                  "tpl_serverless",
			Name:                "vLLM worker",
			Image:               "runpod/worker-vllm:1.0.0",
			Category:            sdktypes.TemplateCategoryNVIDIA,
			Disk:                20,
			Env:                 map[string]string{},
			Ports:               []string{},
			Public:              true,
			Serverless:          true,
			AllowedCudaVersions: []string{},
		},
	})
	if diags.HasError() {
		t.Fatal(diags)
	}

	if state.Source.ValueString() != "verified" {
		t.Fatalf("source = %q, want verified", state.Source.ValueString())
	}
	if len(state.Templates) != 2 {
		t.Fatalf("templates = %d, want 2", len(state.Templates))
	}
	first := state.Templates[0]
	if first.Id.ValueString() != "tpl_public" || first.Name.ValueString() != "RunPod PyTorch" {
		t.Fatalf("first template: %+v", first)
	}
	if !first.StartJupyter.ValueBool() || first.StartSsh.ValueBool() {
		t.Fatalf("first template start flags: %+v", first)
	}
	if first.Mounts == nil || first.Mounts.Persistent == nil ||
		first.Mounts.Persistent.Size.ValueInt64() != 20 {
		t.Fatalf("first template mounts: %+v", first.Mounts)
	}
	second := state.Templates[1]
	if !second.Serverless.ValueBool() {
		t.Fatalf("second template must be serverless: %+v", second)
	}
	if second.Mounts == nil || second.Mounts.Persistent != nil {
		t.Fatalf("second template mounts: %+v", second.Mounts)
	}

	assertDataSourceModelFits(t, NewCatalogTemplatesDataSource, state)
}

func TestFlattenCatalogTemplatesEmpty(t *testing.T) {
	ctx := context.Background()

	state, diags := flattenCatalogTemplates(ctx, string(catalog.CatalogTemplateSourceOfficial), nil)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if state.Templates == nil || len(state.Templates) != 0 {
		t.Fatalf("templates = %v, want an empty list", state.Templates)
	}

	assertDataSourceModelFits(t, NewCatalogTemplatesDataSource, state)
}

// The catalog list is cursor-paginated, so a Read that fires one request
// writes only the first page to state and calls it the whole slice. Both pages
// have to arrive in order, the cursor has to be passed through verbatim, and
// the selected source has to ride along on every page.
func TestCatalogTemplatesDataSourceFollowsPaginationCursor(t *testing.T) {
	ctx := context.Background()

	var queries []string
	srv := pagingServer(t, &queries, "cur_catalog_2",
		`{"templates":[{"id":"tpl_first","name":"first","image":"runpod/pytorch:1.0.2","category":"NVIDIA",`+
			`"disk":20,"public":true,"serverless":false}],`+
			`"pagination":{"hasNextPage":true,"nextCursor":"cur_catalog_2"}}`,
		`{"templates":[{"id":"tpl_second","name":"second","image":"runpod/pytorch:1.0.2","category":"CPU",`+
			`"disk":10,"public":true,"serverless":true}],`+
			`"pagination":{"hasNextPage":false,"nextCursor":null}}`)

	var state catalogTemplatesDataSourceModel
	config := map[string]tftypes.Value{"source": tftypes.NewValue(tftypes.String, "verified")}
	readDataSource(ctx, t, &catalogTemplatesDataSource{client: shimTestClient(t, srv.URL)}, config, &state)

	if len(queries) != 2 {
		t.Fatalf("queries = %q, want two requests", queries)
	}
	for i, wantCursor := range []string{"", "cur_catalog_2"} {
		values, err := url.ParseQuery(queries[i])
		if err != nil {
			t.Fatal(err)
		}
		if values.Get("cursor") != wantCursor || values.Get("source") != "verified" {
			t.Errorf("request %d query = %q, want cursor %q and source verified", i+1, queries[i], wantCursor)
		}
	}
	if len(state.Templates) != 2 ||
		state.Templates[0].Id.ValueString() != "tpl_first" ||
		state.Templates[1].Id.ValueString() != "tpl_second" {
		t.Fatalf("templates = %+v, want both pages in order", state.Templates)
	}
}
