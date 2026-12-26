# Form to upload from iPhone's safari to an s3 bucket

<https://up.dabase.com/> uploads to `s3://s.natalian.org/YYYY-MM-DD/`, served at
<https://s.natalian.org/> by CloudFront.

## How it works

1. The page asks `/presign` for a 5 minute URL and PUTs the file straight to S3.
2. `/notify` publishes to SNS, which triggers the [transcode Lambda](functions/transcode/main.go).
3. The page polls `/status` and swaps in the new link when it's ready. You also get an email.

| Upload | Becomes | With |
| --- | --- | --- |
| .mov | .mp4 | ffmpeg: H.264 CRF 20, HDR tonemapped to SDR |
| .jpg .jpeg | .avif | quality 75 |
| .heic | .jpg | heif-convert, quality 90 |
| .png | .png | oxipng, lossless |
| .webp | .webp | cwebp, quality 82 |
| .mp4 | unchanged | |

When the extension changes, the original is replaced by a 301 redirect, so the
first link keeps working. Redirects need CloudFront's origin to be the S3
*website* endpoint. That and `404.html` were set up by hand, not in
`template.yaml`.

Limits: the Lambda stops after 15 minutes, and the source plus output must fit in
512 MB of `/tmp`. 5 seconds of 4K60 HDR takes about 40 seconds.

## Deploy

    make download-bins   # fresh arm64 binaries, needs Docker
    make deploy          # needs sam, and PASSWORD in the environment

Without sam installed: `uv run --no-project --with aws-sam-cli make deploy`

## Upvia inbox in London

`make deploy-inbox` deploys [a private bucket](inbox/template.yaml) in
eu-west-2, separate from the Singapore app. Uploads stay private, are not
transcoded or copied to s.natalian.org, and expire after 7 days.

The `s3post-inbox` stack outputs the bucket and IAM user names. Create the
access key separately and enter it in Upvia. Keep secrets out of stack outputs
and Git. The key grants only uploads, so Upvia's download links don't work. Its
initial connection check also needs temporary bucket listing and read access
to `uploads/upvia-connection-test-*.txt`. Remove those permissions after setup.
