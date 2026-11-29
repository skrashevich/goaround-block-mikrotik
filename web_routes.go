package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	routeros "github.com/go-routeros/routeros/v3"
)

type webRoute struct {
	ID          string `json:"id"`
	Domain      string `json:"domain"`
	Destination string `json:"destination"`
	Status      string `json:"status"`
}

type webRouteRequest struct {
	Revision int64    `json:"revision"`
	Domain   string   `json:"domain"`
	IPs      []string `json:"ips"`
	ID       string   `json:"id"`
}

func validWebDomain(domain string) bool {
	name := strings.TrimSuffix(domain, ".")
	if len(name) > 253 || !hostnameRegex.MatchString(domain) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) > 63 {
			return false
		}
	}
	return true
}

func validRouteID(id string) bool {
	number, hasPrefix := strings.CutPrefix(id, "*")
	_, err := strconv.ParseUint(number, 16, 64)
	return hasPrefix && err == nil
}

func fetchWebRoutes(c *routeros.Client, gateway, domain string) ([]webRoute, error) {
	query := []string{
		"/ip/route/print",
		"=.proplist=.id,comment,dst-address,gateway,routing-table,routing-mark,dynamic,active,disabled",
		"?gateway=" + gateway,
		"?>comment=",
	}
	if domain != "" {
		query = append(query, "?comment="+domain)
	}
	reply, err := c.RunArgs(query)
	if err != nil {
		return nil, err
	}

	routes := make([]webRoute, 0, len(reply.Re))
	for _, row := range reply.Re {
		fields := row.Map
		id, comment := fields[".id"], fields["comment"]
		if !validRouteID(id) || !validWebDomain(comment) || fields["gateway"] != gateway || (domain != "" && comment != domain) {
			continue
		}
		if routerFlag(fields["dynamic"]) || !isMainRoutingTable(fields["routing-table"]) || !isMainRoutingTable(fields["routing-mark"]) {
			continue
		}
		prefix, err := netip.ParsePrefix(fields["dst-address"])
		if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 32 || !prefix.Addr().IsGlobalUnicast() {
			continue
		}
		status := "inactive"
		switch {
		case routerFlag(fields["disabled"]):
			status = "disabled"
		case routerFlag(fields["active"]):
			status = "active"
		}
		routes = append(routes, webRoute{ID: id, Domain: comment, Destination: prefix.String(), Status: status})
	}
	return routes, nil
}

func isMainRoutingTable(table string) bool {
	return table == "" || table == "main"
}

func routerFlag(value string) bool {
	return value == "true" || value == "yes" || value == "1"
}

func (a *webApp) getRoutes(w http.ResponseWriter, _ *http.Request) {
	state, password := a.snapshot()
	client, err := openWebRouter(state, password)
	if err != nil {
		webError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer client.Close()
	routes, err := fetchWebRoutes(client, state.Gateway, "")
	if err != nil {
		webError(w, http.StatusBadGateway, "Не удалось прочитать маршруты. "+err.Error())
		return
	}
	writeWebJSON(w, http.StatusOK, struct {
		Revision int64      `json:"revision"`
		Routes   []webRoute `json:"routes"`
	}{state.Revision, routes})
}

func previewWebRoutes(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Domain string `json:"domain"`
	}
	if !readWebJSON(w, r, &input) {
		return
	}
	domain := strings.TrimSpace(input.Domain)
	if !validWebDomain(domain) {
		webError(w, http.StatusBadRequest, "Введите имя домена, например opencode.ai.")
		return
	}
	ips, err := resolveDomain(domain)
	if err != nil {
		webError(w, http.StatusBadGateway, "DNS не вернул подходящих IPv4-адресов для "+domain+".")
		return
	}
	addresses := make([]string, 0, len(ips))
	for _, ip := range ips {
		addresses = append(addresses, ip.String())
	}
	slices.Sort(addresses)
	writeWebJSON(w, http.StatusOK, struct {
		Domain string   `json:"domain"`
		IPs    []string `json:"ips"`
	}{domain, addresses})
}

func (a *webApp) changeRoutes(remove bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request webRouteRequest
		if !readWebJSON(w, r, &request) {
			return
		}
		if !validWebDomain(request.Domain) || (request.ID != "" && (!remove || !validRouteID(request.ID))) {
			webError(w, http.StatusBadRequest, "Проверьте имя домена и выбранный маршрут.")
			return
		}
		if !remove && len(request.IPs) == 0 {
			webError(w, http.StatusBadRequest, "Сначала получите IPv4-адреса домена.")
			return
		}
		var ips []net.IP
		for _, address := range request.IPs {
			ip := net.ParseIP(address)
			if !validRouteIP(ip) {
				webError(w, http.StatusBadRequest, "В списке есть недопустимый IPv4-адрес.")
				return
			}
			ips = append(ips, ip)
		}

		a.mu.Lock()
		defer a.mu.Unlock()
		if request.Revision != a.state.Revision {
			webError(w, http.StatusConflict, "Настройки изменились. Обновите страницу и повторите действие.")
			return
		}
		if r.Context().Err() != nil {
			return
		}
		client, err := openWebRouter(a.state, a.password)
		if err != nil {
			webError(w, http.StatusBadGateway, err.Error())
			return
		}
		defer client.Close()
		routes, err := fetchWebRoutes(client, a.state.Gateway, request.Domain)
		if err != nil {
			webError(w, http.StatusBadGateway, "Не удалось прочитать текущие маршруты. "+err.Error())
			return
		}
		changes, err := changeWebRouteSet(client, a.state.Gateway, request, ips, routes, remove)
		if err != nil {
			webError(w, http.StatusBadGateway, fmt.Sprintf("Добавлено: %d. Удалено: %d. %s", changes.Added, changes.Removed, err))
			return
		}
		writeWebJSON(w, http.StatusOK, changes)
	}
}

type routeChanges struct {
	Added   int `json:"added"`
	Removed int `json:"removed"`
}

func changeWebRouteSet(c *routeros.Client, gateway string, request webRouteRequest, ips []net.IP, routes []webRoute, remove bool) (routeChanges, error) {
	var changes routeChanges
	keep := make(map[string]bool, len(ips))
	if !remove {
		existing := make(map[string]bool, len(routes))
		for _, route := range routes {
			existing[route.Destination] = true
		}
		// Keep old routes until RouterOS has confirmed all additions.
		for _, ip := range ips {
			destination := ip.String() + "/32"
			if !keep[destination] && !existing[destination] {
				if err := addRoute(c, ip, request.Domain, gateway, false); err != nil {
					return changes, fmt.Errorf("Не удалось добавить %s. %w", destination, err)
				}
				changes.Added++
			}
			keep[destination] = true
		}
	}
	for _, route := range routes {
		if keep[route.Destination] || (request.ID != "" && request.ID != route.ID) {
			continue
		}
		if err := removeRoute(c, route.ID); err != nil {
			return changes, fmt.Errorf("Не удалось удалить %s. %w", route.Destination, err)
		}
		changes.Removed++
	}
	return changes, nil
}
