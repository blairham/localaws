# Console

A web console at **http://localhost:4566/**, built on [Cloudscape](https://cloudscape.design) (the open-source design system AWS uses for its own console), so it looks and behaves the way AWS users expect. It is localaws's own console, not AWS's: it calls the same AWS APIs on the same port as any SDK, so everything it does is something a test could do.

- Services home: what is running (with a toggle to start or stop each service), the endpoint and the shell exports to point tools at it; a region selector; dark mode; reset.
- **S3**: buckets (create, delete), objects by folder (upload, download, delete).
- **CloudWatch Logs**: log groups (create, delete, retention), streams, events newest first with older pages and live tail, and filter-pattern search across a group.
- **SQS**: queues, standard and FIFO (create, delete, purge), with message counts; send messages, poll, and delete what you received.
- **DynamoDB**: tables (create with a partition and optional sort key, delete); explore items with a scan or a query on the table or any index, sort-key conditions, and paging; create, edit (plain or DynamoDB JSON) and delete items.
- **Secrets Manager**: secrets (store as key/value or plaintext, delete with a waiting period or at once, restore); the value hidden until retrieved; edit to a new version; versions with their staging labels.
- **Parameter Store**: parameters (String, StringList, SecureString; create, edit, delete several at once); a SecureString's value hidden until shown; version history.
- **IAM**: users (attach, detach and inline policies, groups, access keys), roles (trust policy, permissions) and managed policies (versions, attached entities); deleting cleans up what IAM requires gone first. IAM is recorded, never enforced.
- **KMS**: keys of every spec and usage (create with an alias, enable, disable, schedule and cancel deletion), key policy, aliases, rotation, tags.
- **SNS**: topics, standard and FIFO; subscriptions to SQS queues, HTTP(S) and others, with raw delivery and filter policies; publish with a subject and attributes.

Open the endpoint in a browser: a browser's unsigned page load of `/` gets the console, while signed requests (every SDK and the CLI) still reach S3. Console pages route with the URL fragment (`/#/s3/buckets`), so none can collide with a bucket path. STS is API-only. Release archives, the Homebrew bottles and both images (`make image` and the published one) include the console; a plain `go build`, and `brew install --build-from-source`, need `make ui` first (Node 24), and without it the console serves a page saying so. `make ui-dev` serves it from Vite with hot reload against a localaws on :4566.
