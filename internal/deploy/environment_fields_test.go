package deploy

import "testing"

// Plan 0039: the lists say which environment a project and its services are.
func TestProjectsAndServicesNameTheirEnvironment(t *testing.T) {
	g := newSvcRig(t)
	g.create("shop", "web", nil)
	g.create("shop-staging", "web", nil)
	if _, err := g.st.W.Exec(`UPDATE projects SET environment = 'staging', environment_of = 'shop' WHERE name = 'shop-staging'`); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{"shop": {"production", ""}, "shop-staging": {"staging", "shop"}}
	projects := must[ProjectsOut](g, "projects.list", m{}).Projects
	services := must[ServicesOut](g, "services.list", m{}).Services
	if len(projects) != 2 || len(services) != 2 {
		t.Fatalf("%d projects, %d services", len(projects), len(services))
	}
	for _, p := range projects {
		if got := [2]string{p.Environment, p.EnvironmentOf}; got != want[p.Name] {
			t.Errorf("project %s: %v", p.Name, got)
		}
	}
	for _, s := range services {
		if got := [2]string{s.Environment, s.EnvironmentOf}; got != want[s.Project] {
			t.Errorf("service %s: %v", s.Service, got)
		}
	}
}
