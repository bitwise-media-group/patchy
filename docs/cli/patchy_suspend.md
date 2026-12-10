## patchy suspend

Suspend a finding, pausing its progress through the pipeline

### Synopsis

Suspend a finding, pausing its progress through the pipeline.

The action writes only to the finding's spec. A controller sees the change and
moves the phase. Repeating an action that has already taken effect does nothing,
so it is safe to re-run.

Your RBAC decides whether the write is allowed. The CLI checks the 'suspend'
verb before writing, and the cluster's admission policy enforces it for every
client.

`patchy suspend all` suspends patchy as a whole in the namespace. Every controller
stops taking steps: no enrichment, no investigations or fixes, no pushes, pull
requests or issue updates, and no new agent runs. Alerts from scanners are still
recorded, and agent runs already going finish; their results wait. --reason is
shown on every page of the status page. It needs the 'suspend' verb on pipelines,
a separate grant from suspending findings. `patchy resume all` lifts it.

```
patchy suspend (finding <name...>|all) [flags]
```

### Examples

```
  patchy suspend finding my-finding
  patchy suspend finding -l patchy.bitwisemedia.uk/severity=critical
  patchy suspend finding my-finding --dry-run
  patchy suspend all --reason "upgrading patchy to 0.17"
```

### Options

```
      --dry-run[=true|false]   report what would change without writing
  -h, --help[=true|false]      help for suspend
      --reason string          why patchy is suspended, shown on every page of the status page (suspend all only)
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

