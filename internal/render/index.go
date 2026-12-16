package render

import (
	"fmt"
	"html/template"
)

type Service struct{ Host, Title, Summary string }

func (d Document) Service(host string) Service {
	info := obj(d["info"])
	return Service{host, singleLine(info["title"]), singleLine(info["summary"])}
}

func Index(services []Service) string {
	return bounded(func(b *output) {
		b.WriteString("# Joy services\n\n> Discover Joy APIs and MCP tools. Follow each service link for authentication, usage and examples.\n\n## Services\n\n")
		for _, s := range services {
			fmt.Fprintf(b, "- [%s](https://%s/llms.txt): %s\n", line(s.Title), s.Host, line(s.Summary))
		}
	})
}

var IndexHTML = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Joy services</title>
<link rel="stylesheet" href="/docs/tokens.css">
<style>
body{margin:0;background:var(--joy-bg);color:var(--joy-fg);font:var(--joy-text-md)/var(--joy-text-md-leading) var(--joy-font-sans)}
main{max-width:var(--joy-reading-max);margin:var(--joy-space-12) auto;padding:0 var(--joy-page-gutter)}
article{border-top:1px solid var(--joy-border);padding:var(--joy-space-5) 0}
h2{margin:0;font-size:var(--joy-title-lg)}
a{color:var(--joy-accent-text);text-underline-offset:.2em}
nav{display:flex;gap:var(--joy-space-4);font-family:var(--joy-font-mono)}
</style>
</head>
<body><main>
<h1>Joy services</h1>
<p>Browse interactive API docs or start with the <a href="/llms.txt">service index for agents</a>.</p>
{{range .}}<article>
<h2><a href="https://{{.Host}}/docs">{{.Title}}</a></h2>
<p>{{.Summary}}</p>
<nav><a href="https://{{.Host}}/llms.txt">llms.txt</a><a href="https://{{.Host}}/openapi.json">OpenAPI</a></nav>
</article>
{{end}}</main></body>
</html>
`))
