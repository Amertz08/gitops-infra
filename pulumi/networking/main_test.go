package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const (
	tgwType      = "aws:ec2transitgateway/transitGateway:TransitGateway"
	tgwRtType    = "aws:ec2transitgateway/routeTable:RouteTable"
	attachType   = "aws:ec2transitgateway/vpcAttachment:VpcAttachment"
	assocType    = "aws:ec2transitgateway/routeTableAssociation:RouteTableAssociation"
	propType     = "aws:ec2transitgateway/routeTablePropagation:RouteTablePropagation"
	vpcRouteType = "aws:ec2/route:Route"
)

type recordingMocks struct {
	mu         sync.Mutex
	resources  []pulumi.MockResourceArgs
	opsOutputs resource.PropertyMap
}

func (m *recordingMocks) NewResource(args pulumi.MockResourceArgs) (string, resource.PropertyMap, error) {
	m.mu.Lock()
	m.resources = append(m.resources, args)
	m.mu.Unlock()
	outs := args.Inputs.Copy()
	switch args.TypeToken {
	case "pulumi:pulumi:StackReference":
		outs = resource.PropertyMap{"outputs": resource.NewObjectProperty(m.opsOutputs)}
	}
	return args.Name + "_id", outs, nil
}

func (m *recordingMocks) Call(args pulumi.MockCallArgs) (resource.PropertyMap, error) {
	return args.Args, nil
}

func stackConfig(octet string) map[string]string {
	return map[string]string{
		"aws:region":                    "us-east-1",
		"networking:availabilityZones":  `["us-east-1a","us-east-1b"]`,
		"networking:vpcCidr":            "10." + octet + ".0.0/16",
		"networking:publicSubnetCidrs":  `["10.` + octet + `.128.0/24","10.` + octet + `.129.0/24"]`,
		"networking:privateSubnetCidrs": `["10.` + octet + `.0.0/20","10.` + octet + `.16.0/20"]`,
		"networking:vpnClientCidr":      "172.16.0.0/22",
		"networking:opsStackRef":        "org/networking/ops",
		"networking:natGatewayCount":    "2",
		"networking:tgwSubnetCidrs":     `["10.` + octet + `.130.0/28","10.` + octet + `.130.16/28"]`,
		"networking:spokeVpcCidrs":      `["10.1.0.0/16","10.2.0.0/16"]`,
	}
}

func opsStackOutputs() resource.PropertyMap {
	return resource.NewPropertyMapFromMap(map[string]interface{}{
		"vpcCidr":              "10.0.0.0/16",
		"transitGatewayId":     "main-tgw_id",
		"tgwHubRouteTableId":   "tgw-hub-rt_id",
		"tgwSpokeRouteTableId": "tgw-spoke-rt_id",
	})
}

func objectOf(t *testing.T, v resource.PropertyValue) resource.PropertyMap {
	t.Helper()
	if !v.IsObject() {
		t.Fatalf("want object, got %v", v)
	}
	return v.ObjectValue()
}

func runStack(t *testing.T, stack string, opsOutputs resource.PropertyMap, program pulumi.RunFunc) []pulumi.MockResourceArgs {
	t.Helper()
	octet := map[string]string{"ops": "0", "qa": "1", "prod": "2"}[stack]
	raw, err := json.Marshal(stackConfig(octet))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULUMI_CONFIG", string(raw))
	m := &recordingMocks{opsOutputs: opsOutputs}
	if err := pulumi.RunErr(program, pulumi.WithMocks("networking", stack, m)); err != nil {
		t.Fatalf("%s stack: %v", stack, err)
	}
	return m.resources
}

func ofType(rs []pulumi.MockResourceArgs, token string) []pulumi.MockResourceArgs {
	var out []pulumi.MockResourceArgs
	for _, r := range rs {
		if r.TypeToken == token {
			out = append(out, r)
		}
	}
	return out
}

func input(r pulumi.MockResourceArgs, key string) resource.PropertyValue {
	return r.Inputs[resource.PropertyKey(key)]
}

// assertOnlyLink fails unless rs holds exactly one link from attachment to routeTable.
func assertOnlyLink(t *testing.T, kind string, rs []pulumi.MockResourceArgs, attachment, routeTable string) {
	t.Helper()
	if len(rs) != 1 {
		t.Fatalf("want exactly 1 %s, got %d", kind, len(rs))
	}
	if got := input(rs[0], "transitGatewayAttachmentId").StringValue(); got != attachment {
		t.Errorf("%s attachment = %q, want %q", kind, got, attachment)
	}
	if got := input(rs[0], "transitGatewayRouteTableId").StringValue(); got != routeTable {
		t.Errorf("%s route table = %q, want %q", kind, got, routeTable)
	}
}

func assertNoDefaultRouteTable(t *testing.T, rs []pulumi.MockResourceArgs) {
	t.Helper()
	atts := ofType(rs, attachType)
	if len(atts) != 1 {
		t.Fatalf("want 1 VPC attachment, got %d", len(atts))
	}
	for _, k := range []string{"transitGatewayDefaultRouteTableAssociation", "transitGatewayDefaultRouteTablePropagation"} {
		if v := input(atts[0], k); !v.IsBool() || v.BoolValue() {
			t.Errorf("attachment %s = %v, want false", k, v)
		}
	}
}

func TestOpsHubRouting(t *testing.T) {
	rs := runStack(t, "ops", nil, deployOps)

	tgws := ofType(rs, tgwType)
	if len(tgws) != 1 {
		t.Fatalf("want 1 transit gateway, got %d", len(tgws))
	}
	for _, k := range []string{"defaultRouteTableAssociation", "defaultRouteTablePropagation"} {
		if got := input(tgws[0], k).StringValue(); got != "disable" {
			t.Errorf("transit gateway %s = %q, want disable", k, got)
		}
	}
	names := map[string]bool{}
	for _, r := range ofType(rs, tgwRtType) {
		names[r.Name] = true
	}
	if len(names) != 2 || !names["tgw-hub-rt"] || !names["tgw-spoke-rt"] {
		t.Errorf("TGW route tables = %v, want tgw-hub-rt and tgw-spoke-rt", names)
	}
	assertNoDefaultRouteTable(t, rs)
	assertOnlyLink(t, "association", ofType(rs, assocType), "ops-tgw-attach_id", "tgw-hub-rt_id")
	assertOnlyLink(t, "propagation", ofType(rs, propType), "ops-tgw-attach_id", "tgw-spoke-rt_id")
}

func TestSpokesCannotReachEachOther(t *testing.T) {
	opsOutputs := opsStackOutputs()
	for _, tc := range []struct{ stack, otherSpokeCidr string }{
		{"qa", "10.2.0.0/16"},
		{"prod", "10.1.0.0/16"},
	} {
		t.Run(tc.stack, func(t *testing.T) {
			rs := runStack(t, tc.stack, opsOutputs, deploySpoke)
			attachment := tc.stack + "-tgw-attach_id"

			assertNoDefaultRouteTable(t, rs)
			assertOnlyLink(t, "association", ofType(rs, assocType), attachment, "tgw-spoke-rt_id")
			assertOnlyLink(t, "propagation", ofType(rs, propType), attachment, "tgw-hub-rt_id")

			// Spokes route only to ops; VPN clients are SNAT'd inside ops so they need no route.
			got := map[string]int{}
			for _, r := range ofType(rs, vpcRouteType) {
				if v, ok := r.Inputs["transitGatewayId"]; ok && v.IsString() {
					got[input(r, "destinationCidrBlock").StringValue()]++
				}
			}
			if len(got) != 1 || got["10.0.0.0/16"] != 2 {
				t.Errorf("TGW-bound VPC routes = %v, want only 10.0.0.0/16 on 2 route tables", got)
			}
			if got[tc.otherSpokeCidr] != 0 {
				t.Errorf("%s routes %s to the TGW", tc.stack, tc.otherSpokeCidr)
			}
		})
	}
}

// Networking must not own cluster resources, so clusters can be destroyed independently.
func TestNetworkingHasNoClusterResources(t *testing.T) {
	for _, tc := range []struct {
		stack   string
		outputs resource.PropertyMap
		program pulumi.RunFunc
	}{{"ops", nil, deployOps}, {"qa", opsStackOutputs(), deploySpoke}, {"prod", opsStackOutputs(), deploySpoke}} {
		t.Run(tc.stack, func(t *testing.T) {
			for _, r := range runStack(t, tc.stack, tc.outputs, tc.program) {
				if strings.HasPrefix(r.TypeToken, "aws:eks/") || strings.HasPrefix(r.TypeToken, "aws:lb/") {
					t.Errorf("networking %s creates %s (%s)", tc.stack, r.Name, r.TypeToken)
				}
			}
		})
	}
}
