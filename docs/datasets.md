# Project datasets

A dataset is a named bucket and prefix that belongs to one project. Kionga
stores the name and location. The files stay in the object store.

Registering a dataset does not upload files. Import CSV files in the console, or
put files in the bucket with your own storage tools.

## Register

An administrator opens **Langflow**, then **Project datasets**, and selects
**Register**. Kionga asks the object store about the location before it saves:

- If the store says the bucket does not exist, nothing is saved.
- If the store cannot be asked, or a policy denies you `storage:List` on the
  bucket, the dataset is saved and the answer is `unverified`.

The answer is shown once and is not stored. Use **Check location** to ask again.

## See and open

An account with the user role needs all of these to open a dataset:

1. The Langflow service.
2. The project.
3. A storage allocation that includes the dataset's bucket.

Other roles, such as engineer, do not need a storage allocation. Attached
policies narrow access for everyone. `storage:List` covers seeing the dataset and
listing its files, and `storage:Read` covers file contents.

If a project has datasets that a person cannot see, the console shows how many
and what to ask for. It does not show their names or buckets. An agent design
cannot use them either. The datasets a person can see are also in the
**Catalog**, if they have the Catalog service and no policy denies
`catalog:Read` for them.

## Import a CSV file

**Browse files** has an import form for people with the `dataset:Import`
permission. Administrators and operators have it. No other role includes it, so
an administrator grants it for one project and one bucket with a policy, then
attaches the policy to a person or group:

```json
{
  "name": "Import into churn data",
  "statements": [
    {
      "effect": "allow",
      "actions": ["dataset:Import"],
      "resources": ["kionga:project/prj-demo/dataset-bucket/team-data"]
    }
  ]
}
```

The person must also be able to see the dataset. A viewer cannot import, even
with this policy, and neither can an API token that belongs to a viewer. If
the token's owner has no access profile, or Kionga cannot look it up, it refuses
the import. A policy
that already allows `*` on `kionga:project/prj-demo/*` or on `*` also allows
importing. One on `kionga:project/prj-demo` alone does not.

Kionga checks the whole file before it saves anything, by the same rules as the
preview below. The file also needs at least one row under the header, and can be
up to 10 MiB. It is saved in the folder that is open. An API client sends the
file as the body, with `Content-Type: text/csv`.

If the name is taken, the import is refused and nothing is replaced. Kionga looks
for the name first, allows one import of a name at a time, and asks the store to
refuse a name that appeared meanwhile. One case remains. If the store ignores
`If-None-Match`, and another gateway or another tool writes the same new name at
the same moment, the later file wins.

Every attempt that reaches storage is in the audit log, normally with its
outcome:

| Audit action | Meaning |
| --- | --- |
| `dataset.import_started` | Recorded before the store is asked. If no outcome follows, the gateway stopped or could not record it within 10 seconds, and the file may be there. Check the file list. |
| `dataset.imported` | The store confirmed the file. |
| `dataset.import_refused` | Nothing was saved. |
| `dataset.import_unknown` | The store did not confirm it, so the file may be there. Check the file list before you try again. |

Importing adds data only. It does not start training, and the built-in training
pipeline does not read datasets. The storage service must be the same version as
the gateway or newer, and its object store credentials must allow writing.

## Check a location

**Check location** asks the store each time. The answer is one of:

| State | Meaning |
| --- | --- |
| `readable` | Files are listed and one was opened. |
| `listed` | Something is there, but no file was opened. The files may be in subfolders or empty, or a policy may deny reading. |
| `empty` | The bucket exists and nothing is under the prefix. |
| `missing_bucket` | The store has no bucket with this name. |
| `access_denied` | The store refused Kionga's own credentials. |
| `unverified` | The store could not be asked. |

`readable` is about one file at one moment. It does not check the other files.

## Preview a CSV file

**Browse files** lists the dataset's files, up to 500 for each folder. A CSV
file has a preview of its first 20 rows. Kionga uses at most the first 64 KiB
and drops a row that the limit cuts in half. Only that part of the file is
checked.

Column types are inferred from the rows that were read: `integer`, `number`,
`boolean`, `date`, `text` or `empty`. Later rows can differ. A number with a
leading zero, such as a postcode, is `text`.

A preview is refused when that part is empty, is not UTF-8, has an unnamed or
repeated column, has more than 500 columns, or has a row with a different number
of columns. The message gives the line or column where there is one, and never
repeats the file's contents. A preview changes nothing and keeps no copy.
