# Form to upload from iPhone's safari to an s3 bucket

Converts .mov to mp4 to ensure they can be easily shared / played back

PNG / JPEGs are compressed to save space

## Upvia trial in London

Run `make deploy-inbox` to deploy [the private inbox](inbox/template.yaml)
in eu-west-2 independently of the Singapore app. The `s3post-inbox` stack
outputs the bucket and IAM user names. Create the user's access key separately
and enter it directly in Upvia. Keep secrets out of stack outputs and Git.

The user can put objects only in the inbox. S3 expires uploads after one day
and aborts incomplete multipart uploads. Keep your originals. This trial
doesn't trigger conversion, publish to s.natalian.org or send email.
