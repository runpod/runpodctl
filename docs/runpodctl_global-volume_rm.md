## runpodctl global-volume rm

delete a file or folder on a global volume

### Synopsis

delete a file on a global volume, or with --recursive a folder and everything
under it. a large folder takes several api calls; if one fails, running the
command again continues.

```
runpodctl global-volume rm <volume-id> <path> [flags]
```

### Examples

```
  runpodctl global-volume rm abc123 models/model.safetensors
  runpodctl global-volume rm abc123 outputs/ --recursive
```

### Options

```
  -h, --help        help for rm
      --recursive   delete a folder and everything under it
```

### Options inherited from parent commands

```
  -o, --output string   output format (json, yaml) (default "json")
```

### SEE ALSO

* [runpodctl global-volume](runpodctl_global-volume.md)	 - manage global volumes

