package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// waitStub answers each route from a queue of bodies (the last one repeats)
// and records every request as "METHOD path".
type waitStub struct {
	mu       sync.Mutex
	answers  map[string][]string
	requests []string
	bodies   []string
}

func newWaitStub(t *testing.T, answers map[string][]string) (*httptest.Server, *waitStub) {
	t.Helper()
	stub := &waitStub{answers: answers}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		sent, _ := io.ReadAll(r.Body)
		stub.mu.Lock()
		stub.requests = append(stub.requests, route)
		stub.bodies = append(stub.bodies, string(sent))
		queue, ok := stub.answers[route]
		var body string
		if ok {
			body = queue[0]
			if len(queue) > 1 {
				stub.answers[route] = queue[1:]
			}
		}
		stub.mu.Unlock()

		if !ok {
			t.Errorf("unexpected %s", route)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && (r.URL.Path == "/v2/pods" || r.URL.Path == "/v2/serverless") {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, stub
}

// bodyOf returns the body of the first request made to route.
func (s *waitStub) bodyOf(route string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, got := range s.requests {
		if got == route {
			return s.bodies[i]
		}
	}
	return ""
}

func (s *waitStub) sequence() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.requests, ", ")
}

func waitTimeouts(create, update string) timeouts.Value {
	attrTypes := map[string]attr.Type{"create": types.StringType, "update": types.StringType}
	value := func(v string) attr.Value {
		if v == "" {
			return types.StringNull()
		}
		return types.StringValue(v)
	}
	return timeouts.Value{Object: types.ObjectValueMust(attrTypes, map[string]attr.Value{
		"create": value(create),
		"update": value(update),
	})}
}

func podWaitJSON(status, runtime string) string {
	if runtime == "" {
		runtime = "null"
	}
	return fmt.Sprintf(`{"id":"pod_abc","name":"trainer","image":"runpod/pytorch:1.0.2","status":%q,`+
		`"createdAt":"2026-09-17T09:00:00Z","disk":50,"env":{},"ports":[],"dataCenterIds":[],"cost":0.35,"runtime":%s}`,
		status, runtime)
}

const (
	podUp    = `{"uptime":0}`
	podStale = `{"uptime":9999}`
)

func podWaitBase(extra map[string]attr.Value) map[string]attr.Value {
	values := map[string]attr.Value{
		"name":        types.StringValue("trainer"),
		"image":       types.StringValue("runpod/pytorch:1.0.2"),
		"gpu_type_id": types.StringValue("NVIDIA A100 80GB PCIe"),
	}
	for k, v := range extra {
		values[k] = v
	}
	return values
}

func createPodForWait(ctx context.Context, t *testing.T, answers map[string][]string, extra map[string]attr.Value) (*resource.CreateResponse, *waitStub, podResourceModel) {
	t.Helper()
	srv, stub := newWaitStub(t, answers)
	r := &podResource{client: shimTestClient(t, srv.URL)}
	s, raw := shimResourceSchema(ctx, t, r)
	plan := shimObject(ctx, t, s, raw, podWaitBase(extra))

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: raw}}
	initPrivateState(t, &resp.Private)
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: plan}, Config: tfsdk.Config{Schema: s, Raw: plan}}, resp)

	var saved podResourceModel
	resp.State.Get(ctx, &saved)
	return resp, stub, saved
}

func TestPodCreateWaitsForTheContainerWhenAsked(t *testing.T) {
	ctx := context.Background()
	resp, stub, saved := createPodForWait(ctx, t, map[string][]string{
		"POST /v2/pods":        {podWaitJSON("RUNNING", "")},
		"GET /v2/pods/pod_abc": {podWaitJSON("RUNNING", podUp)},
	}, map[string]attr.Value{"wait_for_ready": types.BoolValue(true)})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}

	if got := stub.sequence(); got != "POST /v2/pods, GET /v2/pods/pod_abc" {
		t.Errorf("requests = %s, want the create then one read", got)
	}
	if saved.Runtime.IsNull() {
		t.Error("runtime is null, want the runtime read once the container was up")
	}
}

func TestPodCreateDoesNotWaitByDefault(t *testing.T) {
	ctx := context.Background()
	for name, extra := range map[string]map[string]attr.Value{
		"unset": nil,
		"false": {"wait_for_ready": types.BoolValue(false)},
	} {
		t.Run(name, func(t *testing.T) {
			resp, stub, _ := createPodForWait(ctx, t, map[string][]string{
				"POST /v2/pods": {podWaitJSON("RUNNING", "")},
			}, extra)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			if got := stub.sequence(); got != "POST /v2/pods" {
				t.Errorf("requests = %s, want only the create", got)
			}
		})
	}
}

func TestPodCreateSkipsTheWaitForAStoppedPod(t *testing.T) {
	// desired_state EXITED stops the pod right after create, so there is no
	// container to wait for.
	ctx := context.Background()
	resp, stub, _ := createPodForWait(ctx, t, map[string][]string{
		"POST /v2/pods":                {podWaitJSON("RUNNING", "")},
		"POST /v2/pods/pod_abc/action": {podWaitJSON("EXITED", "")},
	}, map[string]attr.Value{
		"wait_for_ready": types.BoolValue(true),
		"desired_state":  types.StringValue("EXITED"),
	})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "POST /v2/pods, POST /v2/pods/pod_abc/action" {
		t.Errorf("requests = %s, want the create and the stop, no read", got)
	}
}

func TestPodCreateKeepsTheStateWhenTheWaitTimesOut(t *testing.T) {
	// The pod exists and bills, so it is saved (and tainted by the error)
	// rather than left running with nothing in state. The create budget
	// bounds the wait.
	ctx := context.Background()
	resp, _, saved := createPodForWait(ctx, t, map[string][]string{
		"POST /v2/pods":        {podWaitJSON("RUNNING", "")},
		"GET /v2/pods/pod_abc": {podWaitJSON("RUNNING", "")},
	}, map[string]attr.Value{
		"wait_for_ready": types.BoolValue(true),
		"timeouts":       waitTimeouts("100ms", ""),
	})

	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "timed out") {
		t.Fatalf("diagnostics = %v, want a timeout error", resp.Diagnostics)
	}
	if saved.Id.ValueString() != "pod_abc" {
		t.Errorf("id = %q, want the pod saved in state", saved.Id.ValueString())
	}
}

func updatePodForWait(ctx context.Context, t *testing.T, answers map[string][]string, state, plan map[string]attr.Value) (*resource.UpdateResponse, *waitStub, podResourceModel) {
	t.Helper()
	srv, stub := newWaitStub(t, answers)
	r := &podResource{client: shimTestClient(t, srv.URL)}
	s, raw := shimResourceSchema(ctx, t, r)
	stateRaw := shimObject(ctx, t, s, raw, podWaitBase(state))
	planRaw := shimObject(ctx, t, s, raw, podWaitBase(plan))

	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: stateRaw}}
	initPrivateState(t, &resp.Private)
	r.Update(ctx, resource.UpdateRequest{
		Plan:    tfsdk.Plan{Schema: s, Raw: planRaw},
		State:   tfsdk.State{Schema: s, Raw: stateRaw},
		Config:  tfsdk.Config{Schema: s, Raw: planRaw},
		Private: resp.Private,
	}, resp)

	var saved podResourceModel
	resp.State.Get(ctx, &saved)
	return resp, stub, saved
}

func TestPodUpdateWaitsAfterAStartFromDesiredState(t *testing.T) {
	ctx := context.Background()
	resp, stub, saved := updatePodForWait(ctx, t, map[string][]string{
		"POST /v2/pods/pod_abc/action": {podWaitJSON("RUNNING", "")},
		"GET /v2/pods/pod_abc":         {podWaitJSON("EXITED", ""), podWaitJSON("RUNNING", podUp)},
	},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "desired_state": types.StringValue("EXITED"), "status": types.StringValue("EXITED")},
		map[string]attr.Value{
			"id":             types.StringValue("pod_abc"),
			"desired_state":  types.StringValue("RUNNING"),
			"wait_for_ready": types.BoolValue(true),
		})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "GET /v2/pods/pod_abc, POST /v2/pods/pod_abc/action, GET /v2/pods/pod_abc" {
		t.Errorf("requests = %s, want a fresh read, the start and the wait's read, no patch", got)
	}
	if saved.DesiredState.ValueString() != "RUNNING" || saved.Runtime.IsNull() {
		t.Errorf("desired_state = %v, runtime null = %v, want RUNNING with the runtime filled", saved.DesiredState, saved.Runtime.IsNull())
	}
}

func TestPodUpdateRejectsThePreviousContainerAfterAStart(t *testing.T) {
	// After a start the API still reports the old container's runtime for a
	// while. A runtime older than the start must not end the wait.
	ctx := context.Background()
	resp, _, _ := updatePodForWait(ctx, t, map[string][]string{
		"POST /v2/pods/pod_abc/action": {podWaitJSON("RUNNING", "")},
		"GET /v2/pods/pod_abc":         {podWaitJSON("EXITED", ""), podWaitJSON("RUNNING", podStale)},
	},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "desired_state": types.StringValue("EXITED"), "status": types.StringValue("EXITED")},
		map[string]attr.Value{
			"id":             types.StringValue("pod_abc"),
			"desired_state":  types.StringValue("RUNNING"),
			"wait_for_ready": types.BoolValue(true),
			"timeouts":       waitTimeouts("", "100ms"),
		})
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "timed out") {
		t.Fatalf("diagnostics = %v, want a timeout: the stale runtime must not count", resp.Diagnostics)
	}
}

func TestPodUpdateOfOnlyProviderSettingsSendsNothing(t *testing.T) {
	// The PATCH re-sends the image, which restarts the container, so an update
	// that changes only wait_for_ready or timeouts must not make the call; it
	// reads the pod instead.
	ctx := context.Background()
	resp, stub, saved := updatePodForWait(ctx, t, map[string][]string{
		"GET /v2/pods/pod_abc": {podWaitJSON("RUNNING", podUp)},
	},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "status": types.StringValue("RUNNING"), "wait_for_ready": types.BoolValue(true)},
		map[string]attr.Value{
			"id":             types.StringValue("pod_abc"),
			"wait_for_ready": types.BoolValue(false),
			"timeouts":       waitTimeouts("5m", ""),
		})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "GET /v2/pods/pod_abc" {
		t.Errorf("requests = %s, want only a read", got)
	}
	if saved.WaitForReady.ValueBool() || saved.Timeouts.IsNull() {
		t.Errorf("wait_for_ready = %v, timeouts null = %v, want the planned settings saved", saved.WaitForReady, saved.Timeouts.IsNull())
	}
}

func TestPodUpdateStartsAPodThatStoppedSinceTheLastRefresh(t *testing.T) {
	// State still says RUNNING, but the pod has stopped since. With nothing to
	// PATCH, the start must be chosen from a fresh read, not from state.
	ctx := context.Background()
	resp, stub, _ := updatePodForWait(ctx, t, map[string][]string{
		"GET /v2/pods/pod_abc":         {podWaitJSON("EXITED", "")},
		"POST /v2/pods/pod_abc/action": {podWaitJSON("RUNNING", "")},
	},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "desired_state": types.StringValue("RUNNING"), "status": types.StringValue("RUNNING")},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "desired_state": types.StringValue("RUNNING")})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "GET /v2/pods/pod_abc, POST /v2/pods/pod_abc/action" {
		t.Errorf("requests = %s, want a fresh read and then the start", got)
	}
}

func TestPodUpdateWithoutAStartDoesNotWait(t *testing.T) {
	ctx := context.Background()
	resp, stub, _ := updatePodForWait(ctx, t, map[string][]string{
		"PATCH /v2/pods/pod_abc": {podWaitJSON("RUNNING", "")},
	},
		map[string]attr.Value{"id": types.StringValue("pod_abc"), "name": types.StringValue("old")},
		map[string]attr.Value{
			"id":             types.StringValue("pod_abc"),
			"wait_for_ready": types.BoolValue(true),
		})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "PATCH /v2/pods/pod_abc" {
		t.Errorf("requests = %s, want only the patch", got)
	}
}

const endpointMinOneJSON = `{"id":"ep_abc","name":"inference","flashboot":"OFF","createdAt":"2026-09-17T09:00:00Z",` +
	`"scaling":{"type":"QUEUE_DELAY","queueDelay":4},"workers":{"min":1,"max":5},` +
	`"gpu":{"pools":["ADA_24"]},"dataCenterIds":[],"networkVolumes":[]}`

func workersWaitJSON(version int, status string, stale bool, uptime int) string {
	return fmt.Sprintf(`{"endpointVersion":%d,`+
		`"summary":{"total":1,"running":1,"idle":0,"initializing":0,"throttled":0,"unhealthy":0},`+
		`"workers":[{"id":"worker-1","status":%q,"gpuCount":1,"isStale":%t,`+
		`"uptimeSeconds":%d,"startedAt":"2026-09-17T09:00:00Z","version":%d}]}`, version, status, stale, uptime, version)
}

const (
	workersNone = `{"endpointVersion":5,"summary":{"total":0,"running":0,"idle":0,"initializing":0,"throttled":0,"unhealthy":0},"workers":[]}`
)

func endpointWaitObjects(ctx context.Context, t *testing.T, r *serverlessEndpointResource, extra map[string]attr.Value) tftypes.Value {
	t.Helper()
	plan, _ := endpointShimObjects(ctx, t, r, "inference", extra)
	return plan
}

func createEndpointForWait(ctx context.Context, t *testing.T, answers map[string][]string, extra map[string]attr.Value) (*resource.CreateResponse, *waitStub, serverlessEndpointResourceModel) {
	t.Helper()
	srv, stub := newWaitStub(t, answers)
	r := &serverlessEndpointResource{client: shimTestClient(t, srv.URL)}
	s, raw := shimResourceSchema(ctx, t, r)
	_, config := endpointShimObjects(ctx, t, r, "inference", extra)

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: tftypes.NewValue(raw.Type(), nil)}}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: config}, Config: tfsdk.Config{Schema: s, Raw: config}}, resp)

	var saved serverlessEndpointResourceModel
	resp.State.Get(ctx, &saved)
	return resp, stub, saved
}

func TestServerlessEndpointCreateWaitsForWorkersMin(t *testing.T) {
	ctx := context.Background()
	resp, stub, _ := createEndpointForWait(ctx, t, map[string][]string{
		"POST /v2/serverless":               {endpointMinOneJSON},
		"GET /v2/serverless/ep_abc/workers": {workersWaitJSON(5, "RUNNING", false, 8)},
	}, map[string]attr.Value{
		"workers_min":    types.Int64Value(1),
		"wait_for_ready": types.BoolValue(true),
	})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	// One read ends the wait; the other is the deprecated workers read-back
	// every create makes.
	want := "POST /v2/serverless, GET /v2/serverless/ep_abc/workers, GET /v2/serverless/ep_abc/workers"
	if got := stub.sequence(); got != want {
		t.Errorf("requests = %s, want %s", got, want)
	}
}

func TestServerlessEndpointCreateDoesNotWaitByDefault(t *testing.T) {
	ctx := context.Background()
	resp, stub, _ := createEndpointForWait(ctx, t, map[string][]string{
		"POST /v2/serverless":               {endpointMinOneJSON},
		"GET /v2/serverless/ep_abc/workers": {workersNone},
	}, map[string]attr.Value{"workers_min": types.Int64Value(1)})
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != "POST /v2/serverless, GET /v2/serverless/ep_abc/workers" {
		t.Errorf("requests = %s, want the create and the read-back only", got)
	}
}

func TestServerlessEndpointCreateKeepsTheStateWhenTheWaitTimesOut(t *testing.T) {
	ctx := context.Background()
	resp, _, saved := createEndpointForWait(ctx, t, map[string][]string{
		"POST /v2/serverless":               {endpointMinOneJSON},
		"GET /v2/serverless/ep_abc/workers": {workersNone},
	}, map[string]attr.Value{
		"workers_min":    types.Int64Value(1),
		"wait_for_ready": types.BoolValue(true),
		"timeouts":       waitTimeouts("100ms", ""),
	})
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "timed out") {
		t.Fatalf("diagnostics = %v, want a timeout error", resp.Diagnostics)
	}
	if saved.Id.ValueString() != "ep_abc" {
		t.Errorf("id = %q, want the endpoint saved in state", saved.Id.ValueString())
	}
}

func TestServerlessEndpointUpdateWaitsOnlyWhenWorkersRoll(t *testing.T) {
	ctx := context.Background()
	const workersPath = "GET /v2/serverless/ep_abc/workers"
	for _, testCase := range []struct {
		name         string
		stateMin     int64
		planMin      int64
		stateVer     attr.Value
		answered     string // workers answer after the update
		wantWaitRead bool
	}{
		{"configuration version rose", 1, 1, types.Int64Value(5), workersWaitJSON(6, "RUNNING", false, 8), true},
		{"version unchanged", 1, 1, types.Int64Value(5), workersWaitJSON(5, "RUNNING", false, 8), false},
		{"workers_min raised", 0, 1, types.Int64Value(5), workersWaitJSON(5, "RUNNING", false, 8), true},
		{"version not in state", 1, 1, types.Int64Null(), workersWaitJSON(5, "RUNNING", false, 8), false},
		{"version not in state, workers_min raised", 0, 1, types.Int64Null(), workersWaitJSON(5, "RUNNING", false, 8), true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			srv, stub := newWaitStub(t, map[string][]string{
				"PATCH /v2/serverless/ep_abc": {endpointMinOneJSON},
				workersPath:                   {testCase.answered},
			})
			r := &serverlessEndpointResource{client: shimTestClient(t, srv.URL)}
			s, _ := shimResourceSchema(ctx, t, r)
			state := endpointWaitObjects(ctx, t, r, map[string]attr.Value{
				"workers_min": types.Int64Value(testCase.stateMin),
				"version":     testCase.stateVer,
			})
			plan, config := endpointShimObjects(ctx, t, r, "inference", map[string]attr.Value{
				"name":           types.StringValue("renamed"),
				"workers_min":    types.Int64Value(testCase.planMin),
				"wait_for_ready": types.BoolValue(true),
			})

			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: state}}
			r.Update(ctx, resource.UpdateRequest{
				Plan:   tfsdk.Plan{Schema: s, Raw: plan},
				State:  tfsdk.State{Schema: s, Raw: state},
				Config: tfsdk.Config{Schema: s, Raw: config},
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}

			want := "PATCH /v2/serverless/ep_abc, " + workersPath
			if testCase.wantWaitRead {
				want += ", " + workersPath
			}
			if got := stub.sequence(); got != want {
				t.Errorf("requests = %s, want %s", got, want)
			}
		})
	}
}

func TestServerlessEndpointUpdateWaitsForTheNewWorkers(t *testing.T) {
	// After a rollout the old worker is stale and does not count, so the wait
	// fails while only it runs.
	ctx := context.Background()
	srv, _ := newWaitStub(t, map[string][]string{
		"PATCH /v2/serverless/ep_abc":       {endpointMinOneJSON},
		"GET /v2/serverless/ep_abc/workers": {workersWaitJSON(6, "RUNNING", true, 80)},
	})
	r := &serverlessEndpointResource{client: shimTestClient(t, srv.URL)}
	s, _ := shimResourceSchema(ctx, t, r)
	state := endpointWaitObjects(ctx, t, r, map[string]attr.Value{
		"workers_min": types.Int64Value(1),
		"version":     types.Int64Value(5),
	})
	plan, config := endpointShimObjects(ctx, t, r, "inference", map[string]attr.Value{
		"name":           types.StringValue("renamed"),
		"workers_min":    types.Int64Value(1),
		"wait_for_ready": types.BoolValue(true),
		"timeouts":       waitTimeouts("", "100ms"),
	})

	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: state}}
	r.Update(ctx, resource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: s, Raw: plan},
		State:  tfsdk.State{Schema: s, Raw: state},
		Config: tfsdk.Config{Schema: s, Raw: config},
	}, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "timed out") {
		t.Fatalf("diagnostics = %v, want a timeout while only a stale worker runs", resp.Diagnostics)
	}
	var saved serverlessEndpointResourceModel
	resp.State.Get(ctx, &saved)
	if saved.Version.ValueInt64() != 6 {
		t.Errorf("version = %v, want the update saved in state", saved.Version)
	}
}

func TestPodUpdateSendsTheImageOnlyWhenItChanged(t *testing.T) {
	// Sending image restarts the container even with the value it already has,
	// so a rename must not carry it.
	ctx := context.Background()
	for _, testCase := range []struct {
		name      string
		image     string
		wantImage bool
	}{
		{"rename only", "runpod/pytorch:1.0.2", false},
		{"image changed", "runpod/pytorch:2.0.0", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			resp, stub, _ := updatePodForWait(ctx, t, map[string][]string{
				"PATCH /v2/pods/pod_abc": {podWaitJSON("RUNNING", podUp)},
			},
				map[string]attr.Value{"id": types.StringValue("pod_abc"), "status": types.StringValue("RUNNING")},
				map[string]attr.Value{
					"id":    types.StringValue("pod_abc"),
					"name":  types.StringValue("renamed"),
					"image": types.StringValue(testCase.image),
				})
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			body := stub.bodyOf("PATCH /v2/pods/pod_abc")
			if got := strings.Contains(body, `"image"`); got != testCase.wantImage {
				t.Errorf("PATCH body = %s, image sent = %v, want %v", body, got, testCase.wantImage)
			}
		})
	}
}

func TestServerlessEndpointUpdateOfOnlyProviderSettingsSendsNothing(t *testing.T) {
	// The PATCH re-sends the whole configuration, and with template_id set the
	// API re-applies the template, so an update that changes only
	// wait_for_ready or timeouts must not make the call.
	ctx := context.Background()
	const workersPath = "GET /v2/serverless/ep_abc/workers"
	srv, stub := newWaitStub(t, map[string][]string{
		workersPath: {workersWaitJSON(5, "RUNNING", false, 8)},
	})
	r := &serverlessEndpointResource{client: shimTestClient(t, srv.URL)}
	s, _ := shimResourceSchema(ctx, t, r)
	state := endpointWaitObjects(ctx, t, r, map[string]attr.Value{
		"workers_min": types.Int64Value(1),
		"version":     types.Int64Value(5),
	})
	plan, config := endpointShimObjects(ctx, t, r, "inference", map[string]attr.Value{
		"workers_min":    types.Int64Value(1),
		"wait_for_ready": types.BoolValue(true),
		"timeouts":       waitTimeouts("", "5m"),
	})

	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: state}}
	r.Update(ctx, resource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: s, Raw: plan},
		State:  tfsdk.State{Schema: s, Raw: state},
		Config: tfsdk.Config{Schema: s, Raw: config},
	}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatal(resp.Diagnostics)
	}
	if got := stub.sequence(); got != workersPath {
		t.Errorf("requests = %s, want no PATCH", got)
	}
	var saved serverlessEndpointResourceModel
	resp.State.Get(ctx, &saved)
	if !saved.WaitForReady.ValueBool() || saved.Timeouts.IsNull() {
		t.Errorf("wait_for_ready = %v, timeouts null = %v, want the planned settings saved", saved.WaitForReady, saved.Timeouts.IsNull())
	}
}

func TestServerlessEndpointUpdateWithoutAPatchTakesConfigOnlySettingsFromThePlan(t *testing.T) {
	// template_id and the deprecated priorities are never read back, and none
	// of them makes the PATCH worth sending. When they are the only change,
	// the state must still end up with the planned value, or Terraform fails
	// the apply as inconsistent.
	ctx := context.Background()
	const workersPath = "GET /v2/serverless/ep_abc/workers"
	for name, testCase := range map[string]struct {
		before, after map[string]attr.Value
		check         func(serverlessEndpointResourceModel) (string, bool)
	}{
		"template_id removed": {
			before: map[string]attr.Value{"template_id": types.StringValue("tpl_abc")},
			after:  map[string]attr.Value{},
			check: func(m serverlessEndpointResourceModel) (string, bool) {
				return fmt.Sprintf("template_id = %v", m.TemplateId), m.TemplateId.IsNull()
			},
		},
		"gpu_type_priority changed": {
			before: map[string]attr.Value{"gpu_type_priority": types.StringValue("availability")},
			after:  map[string]attr.Value{"gpu_type_priority": types.StringValue("cost")},
			check: func(m serverlessEndpointResourceModel) (string, bool) {
				return fmt.Sprintf("gpu_type_priority = %v", m.GpuTypePriority), m.GpuTypePriority.ValueString() == "cost"
			},
		},
		"gpu_type_priority removed": {
			before: map[string]attr.Value{"gpu_type_priority": types.StringValue("availability")},
			after:  map[string]attr.Value{},
			check: func(m serverlessEndpointResourceModel) (string, bool) {
				return fmt.Sprintf("gpu_type_priority = %v", m.GpuTypePriority), m.GpuTypePriority.IsNull()
			},
		},
		"cpu_flavor_priority changed": {
			before: map[string]attr.Value{"cpu_flavor_priority": types.StringValue("availability")},
			after:  map[string]attr.Value{"cpu_flavor_priority": types.StringValue("cost")},
			check: func(m serverlessEndpointResourceModel) (string, bool) {
				return fmt.Sprintf("cpu_flavor_priority = %v", m.CpuFlavorPriority), m.CpuFlavorPriority.ValueString() == "cost"
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, stub := newWaitStub(t, map[string][]string{
				workersPath: {workersWaitJSON(5, "RUNNING", false, 8)},
			})
			r := &serverlessEndpointResource{client: shimTestClient(t, srv.URL)}
			s, _ := shimResourceSchema(ctx, t, r)
			state := endpointWaitObjects(ctx, t, r, testCase.before)
			plan, config := endpointShimObjects(ctx, t, r, "inference", testCase.after)

			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s, Raw: state}}
			r.Update(ctx, resource.UpdateRequest{
				Plan:   tfsdk.Plan{Schema: s, Raw: plan},
				State:  tfsdk.State{Schema: s, Raw: state},
				Config: tfsdk.Config{Schema: s, Raw: config},
			}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			if got := stub.sequence(); got != workersPath {
				t.Errorf("requests = %s, want no PATCH", got)
			}
			var saved serverlessEndpointResourceModel
			resp.State.Get(ctx, &saved)
			if desc, ok := testCase.check(saved); !ok {
				t.Errorf("saved %s, want the planned value", desc)
			}
		})
	}
}
