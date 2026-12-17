<!--
---
date: "2026-09-07"
date_changed: "2026-12-17"
title: "Encrypting Volumes with LUKS"
tags: []
language: "en"
description: ""
docs_type: ["how_to"]
product_category: ["Integrations"]
translation: ["Integrations", "Kubernetes CSI driver", "Guides", "Encrypting Volumes with LUKS"]
scrape_type: "whole"
priority: 80
---
-->

# Volumes Encrypted with LUKS

To add encryption with LUKS you have to create a dedicate secret containing an encryption passphrase and duplicate the default `hcloud-volumes` storage class with added parameters referencing this secret:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: encryption-secret
  namespace: kube-system
stringData:
  encryption-passphrase: foobar

---
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: hcloud-volumes-encrypted
provisioner: csi.hetzner.cloud
reclaimPolicy: Delete
volumeBindingMode: WaitForFirstConsumer
allowVolumeExpansion: true
parameters:
  csi.storage.k8s.io/node-publish-secret-name: encryption-secret
  csi.storage.k8s.io/node-publish-secret-namespace: kube-system
```

Your nodes might need to have `cryptsetup` installed to mount the Volumes with LUKS.

## Disabling dm-crypt workqueues

By default, dm-crypt queues encryption and decryption to kernel workqueues. Bypassing them can significantly reduce I/O latency, especially for small synchronous writes. Both workqueues can be disabled independently by adding the following keys to the encryption secret:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: encryption-secret
  namespace: kube-system
stringData:
  encryption-passphrase: foobar
  encryption-disable-read-workqueue: "true"
  encryption-disable-write-workqueue: "true"
```

Please consider the following before enabling these options:

- With `encryption-disable-write-workqueue` enabled, writes are encrypted in the context of the process submitting the I/O instead of in kernel threads. The CPU time is therefore accounted to the Pod's cgroup and counts towards its CPU limit.
- Requires Linux 5.9+ on the nodes. Publishing the Volume fails on older kernels.
- The options are applied when the LUKS device is opened. Changing them only affects Volumes after they were unpublished and published again, e.g. by restarting the Pod.

## Using LUKS2

Volumes are formatted with LUKS1 by default. To format new Volumes with LUKS2 instead, add the following key to the encryption secret:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: encryption-secret
  namespace: kube-system
stringData:
  encryption-passphrase: foobar
  encryption-luks-version: luks2
```

Valid values are `luks1` and `luks2`. Please consider the following before enabling this option:

- The version is only used when a Volume is formatted, i.e. when it is published for the first time. Volumes that are already formatted keep their version; changing the key does not convert them.
- LUKS2 Volumes use argon2id with a memory cost of up to 64 MiB to derive the key from the passphrase. The node plugin needs this memory for each Volume it formats or opens at the same time, so a memory limit on its `hcloud-csi-driver` container must leave room for it. If formatting is killed for lack of memory, the Volume is left with a LUKS2 header but no key, and it cannot be opened.
- The LUKS2 header takes 16 MiB of the Volume, the LUKS1 header 2 MiB.
- The volume key of an open Volume is kept in the dm-crypt table and not in the kernel keyring, as with LUKS1, so root on the node can read it. The driver relies on this to resize the Volume without the passphrase. A LUKS2 Volume that was formatted outside the driver and is still open from an older driver version keeps its key in the keyring, and resizing it fails until it was unpublished and published again, e.g. by restarting the Pod.
