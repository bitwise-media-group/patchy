## patchy describe

Show the full detail of one resource

### Synopsis

Show everything known about one resource: state, timeline, what can be done to it, and what
is wrong with it, as the status page words it. Findings, investigations, remediations,
backfill requests, integrations and the pipeline switch have their own view; other kinds
print as YAML.

```
patchy describe <resource> <name> [flags]
```

### Examples

```
  patchy describe finding my-finding
  patchy describe investigation my-finding-inv-1
  patchy describe backfillrequest backfill-x7k2p
  patchy describe integration gh
  patchy describe pipeline patchy
```

### Options

```
  -h, --help[=true|false]   help for describe
```

### Options inherited from parent commands

```
  -A, --all-namespaces[=true|false]   work across every namespace
      --context string                kubeconfig context to use
      --kubeconfig string             path to the kubeconfig file
  -n, --namespace string              namespace to work in (default: the context's)
      --no-color[=true|false]         disable colour and styling
  -o, --output string                 output format: table, wide, json, yaml, name, or markdown (default "table")
      --request-timeout duration      timeout for a single API call (default 30s)
  -v, --verbose[=true|false]          log what the CLI is doing to stderr
```

### SEE ALSO

* [patchy](patchy.md)	 - Work with patchy security findings from the terminal

