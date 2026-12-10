## patchy resume

Resume a suspended finding

### Synopsis

Resume a suspended finding.

The action writes only to the finding's spec. A controller sees the change and
moves the phase. Repeating an action that has already taken effect does nothing,
so it is safe to re-run.

Your RBAC decides whether the write is allowed. The CLI checks the 'resume'
verb before writing, and the cluster's admission policy enforces it for every
client.

`patchy resume all` resumes patchy as a whole after `patchy suspend all`. Held
work carries on from where it stopped: the queue keeps its order, and waiting
periods (accumulation, minimum age, retry windows) leave out the paused time. It
needs the 'resume' verb on pipelines.

```
patchy resume (finding <name...>|all) [flags]
```

### Examples

```
  patchy resume finding my-finding
  patchy resume finding -l patchy.bitwisemedia.uk/severity=critical
  patchy resume finding my-finding --dry-run
  patchy resume all
```

### Options

```
      --dry-run[=true|false]   report what would change without writing
  -h, --help[=true|false]      help for resume
  -l, --selector string        act on every finding matching this label selector
  -y, --yes[=true|false]       do not prompt when acting on more than one finding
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

