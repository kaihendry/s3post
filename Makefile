STACK = s3post-sam
SAM_CLI_TELEMETRY = 0
AWS_PROFILE = mine
AWS_DEFAULT_REGION = ap-southeast-1

DOMAINNAME = up.dabase.com
ACMCERTIFICATEARN = arn:aws:acm:ap-southeast-1:407461997746:certificate/87b0fd84-fb44-4782-b7eb-d9c7f8714908

LIBWEBP_VERSION = 1.6.0
OXIPNG_VERSION = 10.2.1
FFMPEG_RELEASE = n9.1-latest-linuxarm64-gpl-shared-9.1

.PHONY: deploy-inbox deploy build-MainFunction build-TranscodeFunction download-bins validate destroy logs clean

deploy-inbox:
	aws --profile $(AWS_PROFILE) --region eu-west-2 cloudformation deploy \
		--template-file inbox/template.yaml --stack-name s3post-inbox \
		--capabilities CAPABILITY_IAM --no-fail-on-empty-changeset

deploy:
	sam build
	sam deploy --no-progressbar --resolve-s3 \
		--stack-name $(STACK) \
		--parameter-overrides \
			DomainName=$(DOMAINNAME) \
			ACMCertificateArn=$(ACMCERTIFICATEARN) \
			Password=$(PASSWORD) \
		--no-confirm-changeset --no-fail-on-empty-changeset \
		--capabilities CAPABILITY_IAM
	@echo "CNAME: $$(AWS_PROFILE=$(AWS_PROFILE) aws cloudformation describe-stacks --stack-name $(STACK) --region $(AWS_DEFAULT_REGION) --query 'Stacks[0].Outputs[?OutputKey==`CNAME`].OutputValue' --output text)"

build-MainFunction:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o $(ARTIFACTS_DIR)/bootstrap .

build-TranscodeFunction:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o $(ARTIFACTS_DIR)/bootstrap ./functions/transcode/
	cp -f functions/transcode/bin/* $(ARTIFACTS_DIR)/

download-bins:
	rm -rf functions/transcode/bin
	mkdir -p functions/transcode/bin
	# cwebp (arm64, static) from Google libwebp
	curl -fsSLo /tmp/libwebp.tar.gz https://storage.googleapis.com/downloads.webmproject.org/releases/webp/libwebp-$(LIBWEBP_VERSION)-linux-aarch64.tar.gz
	tar xf /tmp/libwebp.tar.gz -C /tmp/
	cp -f /tmp/libwebp-$(LIBWEBP_VERSION)-linux-aarch64/bin/cwebp functions/transcode/bin/
	# oxipng (arm64, static musl) for lossless PNG compression
	curl -fsSLo /tmp/oxipng.tar.gz https://github.com/oxipng/oxipng/releases/download/v$(OXIPNG_VERSION)/oxipng-$(OXIPNG_VERSION)-aarch64-unknown-linux-musl.tar.gz
	tar xf /tmp/oxipng.tar.gz -C /tmp/
	cp -f /tmp/oxipng-$(OXIPNG_VERSION)-aarch64-unknown-linux-musl/oxipng functions/transcode/bin/
	# ffmpeg + ffprobe (arm64, GPL) from FFmpeg-Builds. The static pair is over Lambda's 250MB unzipped limit,
	# so use the shared build. Lambda's default LD_LIBRARY_PATH includes the package root.
	curl -fsSLo /tmp/ffmpeg.tar.xz https://github.com/FFmpeg-Builds/FFmpeg-Builds/releases/download/latest/ffmpeg-$(FFMPEG_RELEASE).tar.xz
	tar xf /tmp/ffmpeg.tar.xz -C /tmp/
	cp -f /tmp/ffmpeg-$(FFMPEG_RELEASE)/bin/ffmpeg /tmp/ffmpeg-$(FFMPEG_RELEASE)/bin/ffprobe functions/transcode/bin/
	for l in /tmp/ffmpeg-$(FFMPEG_RELEASE)/lib/lib*.so.*; do case $$l in *.so.*.*) ;; *) cp -fL $$l functions/transcode/bin/;; esac; done
	# heif-convert (arm64) + non-glibc shared libs from Amazon Linux 2023 for HEIC->JPEG conversion
	docker run --rm --platform linux/arm64 \
		-v $(PWD)/functions/transcode/bin:/out \
		amazonlinux:2023 bash -c \
		"dnf install -y libheif-tools findutils 2>/dev/null >/dev/null && \
		 cp -f /usr/bin/heif-convert /out/ && \
		 ldd /usr/bin/heif-convert | awk '\$$2==\"=>\" && \$$3~/^\// {print \$$3}' | \
		 grep -Ev '/(libc|libm|libdl|librt|libpthread|libresolv|ld-linux).*\.so' | \
		 xargs -I{} cp -f {} /out/"
	chmod +x functions/transcode/bin/*

validate:
	sam validate

destroy:
	aws cloudformation delete-stack --stack-name $(STACK)

logs:
	sam logs --stack-name $(STACK) --tail

clean:
	rm -rf .aws-sam
