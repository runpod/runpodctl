## runpodctl

cli for runpod.io

### Synopsis

runpodctl - manage your ai system.

getting started:
  1. get your api key at https://www.runpod.io/console/user/settings
  2. run: runpodctl doctor (will prompt for key and save it)
  or: export RUNPOD_API_KEY=your-key

resources:
  pod            manage gpu pods
  serverless     manage serverless endpoints (alias: sls)
  template       manage templates (alias: tpl)
  hub            browse the runpod hub
  model          manage model repository
  network-volume manage network volumes (alias: nv)
  global-volume  manage global volumes (alias: gv)
  registry       manage container registry auth (alias: reg)

info:
  user           show account info and balance (alias: me)
  gpu            list available gpu types
  datacenter     list datacenters and availability (alias: dc)
  billing        view billing history

utilities:
  doctor         diagnose and fix cli issues
  ssh            manage ssh keys and connections
  send/receive   transfer files to/from pods

deprecated
  get, create, remove, start, stop, exec, config, get models

serverless development:
  use the runpod sdk: https://github.com/runpod/runpod-python
  project commands exit 1 with an sdk notice on stderr

### Options

```
  -h, --help            help for runpodctl
      --insecure        allow a non-loopback http:// api url, which sends the api key unencrypted (or set RUNPOD_ALLOW_INSECURE_API=1)
  -o, --output string   output format (json, yaml) (default "json")
  -v, --version         print the version of runpodctl
```

### SEE ALSO

* [runpodctl billing](runpodctl_billing.md)	 - view billing history
* [runpodctl completion](runpodctl_completion.md)	 - install shell completion
* [runpodctl datacenter](runpodctl_datacenter.md)	 - list datacenters
* [runpodctl doctor](runpodctl_doctor.md)	 - diagnose and fix cli issues
* [runpodctl global-volume](runpodctl_global-volume.md)	 - manage global volumes
* [runpodctl gpu](runpodctl_gpu.md)	 - list available gpu types
* [runpodctl hub](runpodctl_hub.md)	 - browse the runpod hub
* [runpodctl model](runpodctl_model.md)	 - manage model repository
* [runpodctl network-volume](runpodctl_network-volume.md)	 - manage network volumes
* [runpodctl pod](runpodctl_pod.md)	 - manage gpu pods
* [runpodctl receive](runpodctl_receive.md)	 - receive files or folders
* [runpodctl registry](runpodctl_registry.md)	 - manage container registry auth
* [runpodctl send](runpodctl_send.md)	 - send files or folders
* [runpodctl serverless](runpodctl_serverless.md)	 - manage serverless endpoints
* [runpodctl ssh](runpodctl_ssh.md)	 - manage ssh keys and connections
* [runpodctl template](runpodctl_template.md)	 - manage templates
* [runpodctl update](runpodctl_update.md)	 - update runpodctl cli
* [runpodctl user](runpodctl_user.md)	 - show account info
* [runpodctl version](runpodctl_version.md)	 - print the version

