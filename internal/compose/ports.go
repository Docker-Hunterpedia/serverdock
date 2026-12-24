package compose

import "fmt"

// PortSuggestion is a published port of the file that ServerDock does not open by itself: a
// person opens it on the Ports card of the service, or does not.
type PortSuggestion struct {
	Service       string `json:"service"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol" doc:"tcp or udp"`
	HostIP        string `json:"host_ip,omitempty" doc:"the single address the file binds it to"`
	Published     int    `json:"published,omitempty" doc:"the port the file asks for on the server"`
	Free          int    `json:"free,omitempty" doc:"a port to try instead, when the file's cannot be had; other programs on the server are not checked"`
	Why           string `json:"why"`
}

// suggest lists every published port that is not the web port. taken holds the ports of
// this server that are in use, as "tcp/80".
func suggest(services []Service, taken map[string]bool) []PortSuggestion {
	var out []PortSuggestion
	used := map[string]bool{}
	for k := range taken {
		used[k] = true
	}
	for _, s := range services {
		for _, p := range s.Ports {
			if p.Published != 0 {
				used[fmt.Sprintf("%s/%d", p.Protocol, p.Published)] = true
			}
		}
	}
	for _, s := range services {
		web := webPort(s.Ports, s.ContainerPort)
		for i := range s.Ports {
			p := s.Ports[i]
			isWeb := web == &s.Ports[i]
			// The web port is opened as the service's public port.
			if p.Published == 0 && p.HostIP == "" && p.Protocol == "tcp" || isWeb && p.Published >= 1024 {
				continue
			}
			sg := PortSuggestion{Service: s.Name, ContainerPort: p.Target, Protocol: p.Protocol, HostIP: p.HostIP, Published: p.Published}
			switch {
			case p.Published != 0 && (p.Published < 1024 || taken[fmt.Sprintf("%s/%d", p.Protocol, p.Published)]):
				sg.Why = "ports below 1024 cannot be opened for an app"
				if p.Published >= 1024 {
					sg.Why = "this port is in use on this server"
				}
				for f := max(p.Published%1000+8000, 1024); f <= 65535; f++ {
					if k := fmt.Sprintf("%s/%d", p.Protocol, f); !used[k] {
						used[k], sg.Free = true, f
						break
					}
				}
			case isWeb:
				continue
			case p.HostIP != "":
				sg.Why = "a port bound to one address is not opened by itself"
			case p.Protocol == "udp":
				sg.Why = "a UDP port is opened by a person"
			default:
				sg.Why = "a service has one web port: this one is opened by a person"
			}
			if isWeb {
				sg.Why += "; the web address still serves it through a domain"
			}
			out = append(out, sg)
		}
	}
	return out
}
