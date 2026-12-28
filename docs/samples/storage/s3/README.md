Please refer to the [S3 example](https://github.com/kserve/website/blob/main/docs/model-serving/storage/providers/s3/s3.md) on KServe website repository for deploying InferenceService with S3 storage.

## Temporary AWS credentials

For AWS STS credentials, add the base64-encoded `AWS_SESSION_TOKEN` to the
same Secret as `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` in
[`s3_secret.yaml`](s3_secret.yaml). Omit the token for long-lived access keys.
If the storage initializer already references either access key, the Secret
name and key must match before KServe adds the remaining credentials.

If your Secret uses a different key for the token, set
`credentials.s3.s3SessionTokenName` in the `inferenceservice-config` ConfigMap
or `kserve.storage.s3.sessionTokenName` in Helm. The environment variable
remains `AWS_SESSION_TOKEN`. When the ConfigMap omits the setting, KServe
looks for `AWS_SESSION_TOKEN` first and then `awsSessionToken`.

## S3 prefix matching

To opt in to strict matching in the Python storage initializer, add
`strictPrefix=true` to your S3 storage URI:

```yaml
storageUri: "s3://bucket/models/bert?strictPrefix=true"
```

This matches the exact key `models/bert` or objects under `models/bert/`.
It excludes similarly named keys such as `models/bert-v2/weights` and
`models/bert.joblib`.

Legacy string-prefix matching remains the default during the transition
and logs a deprecation warning. Strict matching will become the default
in a future release. If you rely on partial filename matching, change
`s3://bucket/models/model` to the full object URI, such as
`s3://bucket/models/model.joblib`. For directory downloads, use a
trailing slash, such as `s3://bucket/models/bert/`.
