# Project datasets

A dataset is a named bucket and prefix that belongs to one project. Kionga
stores the name and location. The files stay in the object store.

Registering a dataset does not upload files. There is no import in the console
yet: put files in the bucket with your own storage tools first.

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
