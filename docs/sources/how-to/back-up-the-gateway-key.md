---
myst:
  html_meta:
    "description": "Back up and restore the private key of a gateway, bring your own key, and recover from a KeyReady condition that is False."
    "property=og:description": "Back up and restore the private key of a gateway, bring your own key, and recover from a KeyReady condition that is False."
    "property=og:title": "Back up and restore the gateway key"
    "keywords": "cloud-dialin, key, backup, restore, privateKeySecretRef, KeyReady"
---

# Back up and restore the gateway key

This guide shows you how to back up the private key of a gateway, restore it, and recover when `KeyReady` is `False`.
It covers the generated key and a key that you bring yourself.

A new key breaks every remote's configuration, because each remote holds the gateway's public key.
The controller never replaces a generated key that existed.
For the reasons, see the {ref}`KeyReady reference <conditions-keyready>`.

The commands on this page use two shell variables.
Set them to the name and the namespace of your gateway:

```shell
GATEWAY=main
NAMESPACE=docs
```

(back-up-the-gateway-key-backup)=
## Back up the key

Back up the key once, right after you create the gateway.
The controller generates it into the Secret `<gateway>-key`, in the data entry `privateKey`.

This command writes a file that holds only the key:

```shell
kubectl --namespace "$NAMESPACE" get secret "$GATEWAY-key" --output jsonpath='{.data.privateKey}' | base64 --decode | kubectl --namespace "$NAMESPACE" create secret generic "$GATEWAY-key" --dry-run=client --output yaml --from-file=privateKey=/dev/stdin > "$GATEWAY-key-backup.yaml"
```

The key passes through a pipe.
It never appears on a command line, where the process list would show it to other users of the machine.

Check the file before you rely on it.
The first command derives the public key from the file with `wg pubkey` from the WireGuard tools.
The second command prints the gateway's public key.

```shell
kubectl --namespace "$NAMESPACE" create --dry-run=client --filename "$GATEWAY-key-backup.yaml" --output jsonpath='{.data.privateKey}' | base64 --decode | wg pubkey
kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.publicKey}'
```

Both commands print the same key.
A backup command that could not read the Secret still writes a file, with an empty key.
For such a file, `wg pubkey` prints `Key is not the correct length or format`.
Correct the variables, and write the backup again.

The file has no owner reference, no UID, and no resource version.
That is deliberate.
The owner reference of a copy of the live Secret names the gateway by UID.
A gateway that you create again has a new UID.
The garbage collector then deletes the restored Secret.
The section {ref}`back-up-the-gateway-key-restore` shows this.

The file holds the private key in clear text.
Store it where you store other secrets.
Anyone with the file can impersonate the gateway.

Back up again when you switch a gateway to another key.
A gateway with `privateKeySecretRef` has no generated key to back up.
See {ref}`back-up-the-gateway-key-own-key`.

(back-up-the-gateway-key-restore)=
## Restore the key

Apply the backup file to restore a Secret that you lost:

```shell
kubectl --namespace "$NAMESPACE" apply --filename "$GATEWAY-key-backup.yaml"
```

The controller checks a gateway with `KeyReady=False` every 10 seconds.
Within that time the condition turns `True`, and `status.publicKey` stays the same.
The controller adopts the restored Secret: it sets the gateway as the Secret's controller.
Deleting the gateway then deletes the key again.

The command prints `secret/main-key created` for the gateway `main`.
Read the Secret's owner references:

```shell
kubectl --namespace "$NAMESPACE" get secret "$GATEWAY-key" --output jsonpath='{.metadata.ownerReferences}'
```

The gateway is the controller:

```text
[{"apiVersion":"dialin.bluedynamics.eu/v1alpha1","blockOwnerDeletion":true,"controller":true,"kind":"DialinGateway","name":"main","uid":"8d222a16-99ad-4fd9-a967-3c0a92b8e6a0"}]
```

(back-up-the-gateway-key-restore-recreated)=
### Restore the key of a gateway that you create again

When you delete a gateway, the garbage collector deletes `<gateway>-key`.
A gateway that you create again generates a new key at once.
Applying the backup then changes the Secret to the old key, and `KeyReady` becomes `False` with the reason `GeneratedKeyChanged`.

Restore the old key before you create the gateway again:

1. Delete the gateway, and wait until the Secret `<gateway>-key` no longer exists:

   ```shell
   kubectl --namespace "$NAMESPACE" delete dialingateway "$GATEWAY"
   kubectl --namespace "$NAMESPACE" wait --for=delete secret/"$GATEWAY-key" --timeout=60s
   ```

   The second command returns once the garbage collector has deleted the Secret.

2. Apply the backup:

   ```shell
   kubectl --namespace "$NAMESPACE" apply --filename "$GATEWAY-key-backup.yaml"
   ```

3. Create the gateway again from its manifest, here saved as `gateway.yaml`:

   ```shell
   kubectl apply --filename gateway.yaml
   ```

The new gateway has no `status.publicKey`.
It adopts the Secret that has no controller.
Its `status.publicKey` equals the old key.
After 60 seconds the Secret still exists, with the new gateway as its controller.
The UID is the new gateway's:

```text
[{"apiVersion":"dialin.bluedynamics.eu/v1alpha1","blockOwnerDeletion":true,"controller":true,"kind":"DialinGateway","name":"main","uid":"eaf525da-6be2-45bc-8562-e9a70684417d"}]
```

(back-up-the-gateway-key-stale-owner)=
### A backup that keeps its owner reference

A copy of the live Secret, such as the output of `kubectl get secret --output yaml`, keeps its `ownerReferences`.
Those name the UID of the gateway that no longer exists.
The garbage collector finds no owner and deletes the Secret within seconds of the restore.
Apply such a copy after you deleted the gateway, and the command prints `secret/main-key created`.
Ten seconds later the Secret does not exist any more:

```text
Error from server (NotFound): secrets "main-key" not found
```

Use the backup command of {ref}`back-up-the-gateway-key-backup`, and the stale owner reference never exists.

(back-up-the-gateway-key-own-key)=
## Bring your own key

Set `spec.privateKeySecretRef` to the name of a Secret that you manage.
The Secret holds the entry `privateKey`, a base64 key like the output of `wg genkey`.

```yaml
apiVersion: dialin.bluedynamics.eu/v1alpha1
kind: DialinGateway
metadata:
  name: main
  namespace: docs
spec:
  nodeSelector:
    dialin.bluedynamics.eu/gateway: docs
  tunnelAddress: 10.33.0.1/24
  privateKeySecretRef:
    name: own-key
```

The controller reads this Secret and never changes it.
It does not guard the key either, because you may change a Secret you manage on purpose.
The Secret has no owner reference to the gateway.
Deleting the gateway does not delete it.
Back it up as you back up any other Secret of yours.

If the Secret does not exist, `KeyReady` is `False` with the reason `SecretNotFound`.
If it lacks the entry or holds an invalid key, the reason is `InvalidKey`.
Correct the Secret, and the controller continues within 10 seconds.

(back-up-the-gateway-key-switch)=
### Switch between the two ways

Adding or removing `privateKeySecretRef` changes the key the gateway uses.
The public key changes with it.
Every remote needs the new public key.
Read `status.publicKey` before and after each change.
In a test with the gateway `main` and the Secret `own-key`, the key changed as follows:

| State of the gateway | `status.publicKey` |
|---|---|
| Generated key in `main-key` | `KYlNGvhulyS33C1TCbSio7hgpBQYYcdRbx3tL99SjWE=` |
| `privateKeySecretRef` set to `own-key` | `6PyJf0vDtLnwzftCMj4JjBiI2GkKGLKjldjACTU2wxI=` |
| Reference removed, `main-key` still present | `KYlNGvhulyS33C1TCbSio7hgpBQYYcdRbx3tL99SjWE=` |

Set the reference with a patch, and remove it with another:

```shell
kubectl --namespace "$NAMESPACE" patch dialingateway "$GATEWAY" --type merge --patch '{"spec":{"privateKeySecretRef":{"name":"own-key"}}}'
kubectl --namespace "$NAMESPACE" patch dialingateway "$GATEWAY" --type json --patch '[{"op":"remove","path":"/spec/privateKeySecretRef"}]'
```

Removing the reference switches the gateway to `<gateway>-key`:

- If that Secret exists and has the gateway as its controller, the gateway uses it.
  The public key is the one of that Secret.
- If that Secret exists and has no controller, the controller adopts it and the gateway uses its key.
  A user Secret with that name becomes the gateway's key, and deleting the gateway deletes it.
- If the Secret does not exist, the controller generates a new key into it.
  The public key is new.
- If that Secret exists and another object controls it, `KeyReady` is `False` with the reason `SecretNotOwned`.
  The gateway does not use the Secret.
  See {ref}`back-up-the-gateway-key-recover-not-owned`.

While the pods still use the referenced Secret, the controller skips the checks for a missing and a changed generated key.
The check for a Secret that another object controls still applies.
Back up the new generated key after the switch, as in {ref}`back-up-the-gateway-key-backup`.

(back-up-the-gateway-key-recover)=
## Recover from `KeyReady=False`

Read the condition first:

```shell
kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.conditions[?(@.type=="KeyReady")]}'
```

While `KeyReady` is `False`, the controller stops the reconcile.
The DaemonSet, the pods, and `status.publicKey` stay as they were.
The controller checks again every 10 seconds.
Each recovery below restores the gateway's key from a backup.
Every remote's configuration then stays valid.
Without a backup, delete the gateway and create it again.
The new gateway generates a new key.
Every remote then needs its public key.

(back-up-the-gateway-key-recover-missing)=
### `GeneratedKeyMissing`

The Secret `<gateway>-key` no longer exists, and `status.publicKey` has a value.
The controller creates nothing:

```text
Secret main-key is missing. The gateway's key, public key frwK72o7AD9ayhvaxbxmTw1t68+/mItqFvRZ+Qb3wQY=, was generated into it. Restore the Secret from a backup, or delete the gateway and create it again for a new key, which changes every remote config.
```

Apply the backup file as in {ref}`back-up-the-gateway-key-restore`.

(back-up-the-gateway-key-recover-changed)=
### `GeneratedKeyChanged`

The Secret exists and holds another key than the one in `status.publicKey`.
A wrong backup or an edit by hand causes this.
The controller neither uses nor adopts the Secret:

```text
Secret main-key holds the key with public key 718a/aShiL8ZBKL5VjM2eGsNhNVqP8YVyQnktDH8uHo=, but the gateway's key has public key frwK72o7AD9ayhvaxbxmTw1t68+/mItqFvRZ+Qb3wQY=. Restore the Secret with the key of frwK72o7AD9ayhvaxbxmTw1t68+/mItqFvRZ+Qb3wQY=, or delete the gateway and create it again for a new key, which changes every remote config.
```

Delete the Secret, then apply the backup file:

```shell
kubectl --namespace "$NAMESPACE" delete secret "$GATEWAY-key"
kubectl --namespace "$NAMESPACE" apply --filename "$GATEWAY-key-backup.yaml"
```

If you keep more than one backup, pick the one whose public key matches the message.

(back-up-the-gateway-key-recover-not-owned)=
### `SecretNotOwned`

Another object controls the Secret `<gateway>-key`.
The gateway does not use the Secret.
The message names the owner and what follows the delete of the Secret.
For a gateway with a public key and a ConfigMap as the owner, it reads:

```text
Secret main-key is controlled by ConfigMap other, UID ff87b3c5-c5d1-4e71-94b0-b92e35c87c59, not by this gateway, which does not use it. If that owner was deleted, the garbage collector deletes the Secret. Then restore the Secret with the gateway's key, public key frwK72o7AD9ayhvaxbxmTw1t68+/mItqFvRZ+Qb3wQY=, from a backup.
```

For a gateway without a public key, the message says that the gateway then generates a new key.

```{versionchanged} 0.1.1
The message says what follows the delete of the Secret, for a gateway with and without a public key.
```

The recovery depends on whether the gateway has a `status.publicKey`.
Read it:

```shell
kubectl --namespace "$NAMESPACE" get dialingateway "$GATEWAY" --output jsonpath='{.status.publicKey}'
```

**The gateway has a public key.**
If the owner no longer exists, wait for the garbage collector.
After it deleted the Secret, the condition becomes `GeneratedKeyMissing`, and the controller still creates nothing.
Apply the backup file.
If the owner exists, delete the Secret and apply the backup.

**The gateway has no public key.**
This happens when you create a gateway again while the old gateway's `<gateway>-key` still exists.
The message then names a `DialinGateway` of the same name with the old UID.
Once the garbage collector has deleted the Secret, the gateway generates a new key at its next check.
Applying the backup afterward gives `GeneratedKeyChanged`.
Restore the old key as {ref}`back-up-the-gateway-key-restore-recreated` shows: delete the gateway, apply the backup, and create the gateway again.
If the owner is another object that still exists, delete the Secret yourself after you delete the gateway.

(back-up-the-gateway-key-timing)=
## What to expect over time

`KeyReady` reflects the Secret as of the gateway's last reconcile.
The controller does not watch Secrets.
Node status updates trigger the reconcile at least every few minutes per node.
A deleted Secret showed as `GeneratedKeyMissing` after 343 seconds in a test.
Changes to the gateway, its pods, its DaemonSet, and its sites trigger it too.
To trigger the check at once, change an annotation on the gateway:

```shell
kubectl --namespace "$NAMESPACE" annotate dialingateway "$GATEWAY" touched="$(date +%s)" --overwrite
```

Once `KeyReady` is `False`, the controller checks every 10 seconds.
A restore takes effect within 10 seconds.

The gateway pods read the key at start.
A running pod keeps the key it has read while the Secret is missing.
A pod that starts while the Secret is missing waits for it.
It answers `/healthz` with 200 and `/readyz` with 503, and the kubelet does not restart it.
See {ref}`gateway-pod-health` for the log lines of the wait.
After you restore the Secret, the waiting pod starts.
