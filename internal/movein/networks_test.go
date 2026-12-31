package movein

import (
	"reflect"
	"testing"
)

func TestNetworksOfOldApps(t *testing.T) {
	app := func(name, stack string, nets ...string) NetApp {
		return NetApp{Name: name, Stack: stack, Networks: nets}
	}
	none := NetPlan{Own: []Network{}, Outside: []Network{}, NoInternet: []string{}}
	for name, c := range map[string]struct {
		apps     []NetApp
		internal []string
		want     NetPlan
	}{
		"the panel's network only":       {apps: []NetApp{app("web", "", "dokploy-network"), app("db", "", "dokploy-network")}, want: none},
		"a stack on its default network": {apps: []NetApp{app("web", "s", "s_default", "dokploy-network"), app("db", "s", "s_default")}, want: none},
		"a stack that keeps its database apart": {
			apps:     []NetApp{app("proxy", "s", "front"), app("web", "s", "front", "back"), app("db", "s", "back")},
			internal: []string{"back"},
			want: NetPlan{Own: []Network{{"back", []string{"db", "web"}}, {"front", []string{"proxy", "web"}}}, Outside: []Network{},
				NoInternet: []string{"db"}},
		},
		"a network across stacks": {
			apps: []NetApp{app("web", "s", "s_default", "shared"), app("api", "t", "shared")},
			want: NetPlan{Own: []Network{}, Outside: []Network{{"shared", []string{"api", "web"}}}, NoInternet: []string{}},
		},
		"a network of an app without a stack": {
			apps: []NetApp{app("web", "", "mine", "mine")},
			want: NetPlan{Own: []Network{}, Outside: []Network{{"mine", []string{"web"}}}, NoInternet: []string{}},
		},
		"no network": {apps: []NetApp{app("web", "")}, want: none},
	} {
		if got := Networks(c.apps, c.internal, PanelNetworks); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
