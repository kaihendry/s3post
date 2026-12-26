# Form to upload from iPhone's safari to an s3 bucket

Converts .mov to mp4 to ensure they can be easily shared / played back

PNG / JPEGs are compressed to save space

## Upvia inbox in London

`make deploy-inbox` deploys [a private bucket](inbox/template.yaml) in
eu-west-2, separate from the Singapore app. Uploads stay private, are not
transcoded or copied to s.natalian.org, and expire after 7 days.

The `s3post-inbox` stack outputs the bucket and IAM user names. Create the
access key separately and enter it in Upvia. Keep secrets out of stack outputs
and Git. The key grants only uploads, so Upvia's download links don't work. Its
initial connection check also needs temporary bucket listing and read access
to `uploads/upvia-connection-test-*.txt`. Remove those permissions after setup.
