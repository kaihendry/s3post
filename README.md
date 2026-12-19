# Form to upload from iPhone's safari to an s3 bucket

Converts .mov to mp4 to ensure they can be easily shared / played back

PNG / JPEGs are compressed to save space

## Upload from Upvia

Share a photo or video to Upvia. New files in the private London inbox
become **public** after conversion. The London Lambda writes the result
to `https://s.natalian.org/YYYY-MM-DD/name-12345678.ext` in Singapore
and sends the link through the existing SNS email subscription. Use the
emailed link. Upvia's own download links require read access to the inbox.

The date is the S3 event date in UTC. The suffix is the first eight characters
of Upvia's upload ID. Conditional writes protect existing public files.
Only `uploads/<uuid>_<filename>` media up to 256 MiB is processed.
Connection probes, unsupported types and larger files are skipped.

| Source | Published file |
| --- | --- |
| JPEG | AVIF with orientation applied |
| HEIC, HEIF | JPEG |
| PNG | Lossless WebP |
| WebP | WebP |
| MOV | H.264 MP4 with a maximum dimension of 1920 pixels |
| MP4 | MP4 with the original video and audio streams |

## Deploy the London inbox

Run `make download-bins` once to prepare the Linux ARM64 encoders, then
`make deploy-inbox` to build and deploy [the London stack](inbox/template.yaml).
The Makefile looks up the SAM artifact bucket in eu-west-2 and NotifyTopic
in the Singapore stack. Override `INBOX_ARTIFACTS` or `NOTIFY_TOPIC` if needed.
Keep the Singapore notification topic and its subscription when retiring Safari.

The `s3post-inbox` stack outputs the bucket, IAM user and processor names.
Create the access key separately and enter it in Upvia. Keep secrets out of
stack outputs and Git. The key grants only uploads to the inbox. Upvia's
initial connection check also needs temporary bucket listing and read access
to `uploads/upvia-connection-test-*.txt`. Remove those permissions after setup.
Keep your originals. S3 applies a one-day expiration rule to all inbox objects,
including files that fail conversion, and aborts incomplete multipart uploads.
