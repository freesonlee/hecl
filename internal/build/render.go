package build

import (
	"fmt"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
)

type source struct {
	name string // path relative to the source root
	data []byte
}

// render runs Helm's template engine; the result is keyed like templates.
func render(helpers, templates []source, values map[string]any) (map[string]string, error) {
	c := &chart.Chart{Metadata: &chart.Metadata{APIVersion: "v2", Name: "hecl", Version: "0.0.0"}}
	for _, s := range append(append([]source{}, helpers...), templates...) {
		c.Templates = append(c.Templates, &chart.File{Name: "templates/" + s.name, Data: s.data})
	}
	out, err := engine.Engine{}.Render(c, chartutil.Values{
		"Values":       deepCopy(values),
		"Chart":        c.Metadata,
		"Release":      map[string]any{"Name": "hecl", "Namespace": "default", "Service": "hecl"},
		"Capabilities": chartutil.DefaultCapabilities,
	})
	if err != nil {
		return nil, fmt.Errorf("template: %s", strings.ReplaceAll(err.Error(), "hecl/templates/", ""))
	}
	res := map[string]string{}
	for _, t := range templates {
		res[t.name] = out["hecl/templates/"+t.name]
	}
	return res, nil
}

func deepCopy(v any) any {
	switch v := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(v))
		for k, x := range v {
			m[k] = deepCopy(x)
		}
		return m
	case []any:
		l := make([]any, len(v))
		for i, x := range v {
			l[i] = deepCopy(x)
		}
		return l
	}
	return v
}

// snippet shows the rendered lines around a problem.
func snippet(text string, line int) string {
	lines := strings.Split(text, "\n")
	var b strings.Builder
	for i := line - 2; i <= line; i++ {
		if i >= 0 && i < len(lines) {
			mark := " "
			if i == line-1 {
				mark = ">"
			}
			fmt.Fprintf(&b, "\n    %s %4d | %s", mark, i+1, lines[i])
		}
	}
	return b.String()
}
