package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/juansoler/bdr/packages/bdrclient"
)

func resolveAgentID(ctx context.Context, c *bdrclient.Client, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", usageErrorf("falta el identificador o hostname del equipo")
	}
	list, err := c.ListAgents(ctx)
	if err != nil {
		return "", err
	}
	var prefixMatches []string
	var hostMatches []string
	for _, a := range list.Items {
		if a.ID == ref {
			return a.ID, nil
		}
		if strings.EqualFold(a.Hostname, ref) {
			hostMatches = append(hostMatches, a.ID)
		} else if strings.HasPrefix(a.ID, ref) {
			prefixMatches = append(prefixMatches, a.ID)
		}
	}
	if len(hostMatches) == 1 {
		return hostMatches[0], nil
	}
	if len(hostMatches) > 1 {
		return "", fmt.Errorf("hostname %q ambiguo (%d equipos): usa el ID (%s)", ref, len(hostMatches), strings.Join(hostMatches, ", "))
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	if len(prefixMatches) > 1 {
		return "", fmt.Errorf("prefijo de ID %q ambiguo (%s)", ref, strings.Join(prefixMatches, ", "))
	}
	return "", notFoundErrorf("equipo %q no encontrado", ref)
}

func resolveGroupID(ctx context.Context, c *bdrclient.Client, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", usageErrorf("falta el ID o nombre del grupo")
	}
	list, err := c.ListGroups(ctx)
	if err != nil {
		return "", err
	}
	var nameMatches, prefixMatches []string
	for _, g := range list.Items {
		if g.ID == ref {
			return g.ID, nil
		}
		if strings.EqualFold(g.Name, ref) {
			nameMatches = append(nameMatches, g.ID)
		} else if strings.HasPrefix(g.ID, ref) {
			prefixMatches = append(prefixMatches, g.ID)
		}
	}
	if len(nameMatches) == 1 {
		return nameMatches[0], nil
	}
	if len(nameMatches) > 1 {
		return "", fmt.Errorf("nombre de grupo %q ambiguo (%s)", ref, strings.Join(nameMatches, ", "))
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	return "", notFoundErrorf("grupo %q no encontrado", ref)
}

func resolvePlanID(ctx context.Context, c *bdrclient.Client, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", usageErrorf("falta el ID o nombre del plan")
	}
	list, err := c.ListPlans(ctx)
	if err != nil {
		return "", err
	}
	var nameMatches, prefixMatches []string
	for _, p := range list.Items {
		if p.ID == ref {
			return p.ID, nil
		}
		if strings.EqualFold(p.Name, ref) {
			nameMatches = append(nameMatches, p.ID)
		} else if strings.HasPrefix(p.ID, ref) {
			prefixMatches = append(prefixMatches, p.ID)
		}
	}
	if len(nameMatches) == 1 {
		return nameMatches[0], nil
	}
	if len(nameMatches) > 1 {
		return "", fmt.Errorf("nombre de plan %q ambiguo (%s)", ref, strings.Join(nameMatches, ", "))
	}
	if len(prefixMatches) == 1 {
		return prefixMatches[0], nil
	}
	return "", notFoundErrorf("plan %q no encontrado", ref)
}
