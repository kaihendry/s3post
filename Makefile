STACK = s3post-sam
SAM_CLI_TELEMETRY = 0
AWS_PROFILE = mine
AWS_DEFAULT_REGION = ap-southeast-1

DOMAINNAME = up.dabase.com
ACMCERTIFICATEARN = arn:aws:acm:ap-southeast-1:407461997746:certificate/87b0fd84-fb44-4782-b7eb-d9c7f8714908

LONDON = aws --profile $(AWS_PROFILE) --region eu-west-2
INBOX_ARTIFACTS ?= $(shell $(LONDON) cloudformation describe-stacks --stack-name aws-sam-cli-managed-default --query 'Stacks[0].Outputs[?OutputKey==`SourceBucket`].OutputValue' --output text)
NOTIFY_TOPIC ?= $(shell aws --profile $(AWS_PROFILE) --region $(AWS_DEFAULT_REGION) cloudformation describe-stack-resource --stack-name $(STACK) --logical-resource-id NotifyTopic --query StackResourceDetail.PhysicalResourceId --output text)

.PHONY: package-inbox deploy-inbox
package-inbox:
	@for bin in ffmpeg ffprobe heif-convert cwebp; do test -x functions/transcode/bin/$$bin || { echo "Missing $$bin. Run make download-bins"; exit 1; }; done
	mkdir -p .aws-sam/inbox
	$(MAKE) build-TranscodeFunction ARTIFACTS_DIR=.aws-sam/inbox
	$(LONDON) cloudformation package --template-file inbox/template.yaml \
		--s3-bucket $(INBOX_ARTIFACTS) --s3-prefix s3post-inbox \
		--output-template-file .aws-sam/inbox.yaml

deploy-inbox: package-inbox
	$(LONDON) cloudformation deploy --template-file .aws-sam/inbox.yaml \
		--stack-name s3post-inbox --parameter-overrides NotifyTopic=$(NOTIFY_TOPIC) \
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
	cp functions/transcode/bin/* $(ARTIFACTS_DIR)/

download-bins:
	mkdir -p functions/transcode/bin
	# jpegtran + libjpeg.so.62 (arm64) from libjpeg-turbo
	curl -Lo /tmp/ljt.deb https://github.com/libjpeg-turbo/libjpeg-turbo/releases/download/3.1.4.1/libjpeg-turbo-official_3.1.4.1_arm64.deb
	cd /tmp && mkdir -p ljt && ar x ljt.deb && tar xf data.tar.xz -C ljt/
	cp /tmp/ljt/opt/libjpeg-turbo/bin/jpegtran functions/transcode/bin/
	cp /tmp/ljt/opt/libjpeg-turbo/lib64/libjpeg.so.62 functions/transcode/bin/
	# cwebp (arm64, static) from Google
	curl -Lo /tmp/libwebp.tar.gz https://storage.googleapis.com/downloads.webmproject.org/releases/webp/libwebp-1.6.0-linux-aarch64.tar.gz
	tar xf /tmp/libwebp.tar.gz -C /tmp/
	cp /tmp/libwebp-1.6.0-linux-aarch64/bin/cwebp functions/transcode/bin/
	# ffmpeg (arm64, static) from johnvansickle.com
	curl -Lo /tmp/ffmpeg.tar.xz https://johnvansickle.com/ffmpeg/releases/ffmpeg-release-arm64-static.tar.xz
	tar xf /tmp/ffmpeg.tar.xz -C /tmp/
	cp /tmp/ffmpeg-*-arm64-static/ffmpeg /tmp/ffmpeg-*-arm64-static/ffprobe functions/transcode/bin/
	# heif-convert (arm64) + shared libs from Amazon Linux 2023 for HEIC->JPEG conversion
	docker run --rm --platform linux/arm64 \
		-v $(PWD)/functions/transcode/bin:/out \
		amazonlinux:2023 bash -c \
		"dnf install -y libheif-tools findutils 2>/dev/null >/dev/null && \
		 cp /usr/bin/heif-convert /out/ && \
		 ldd /usr/bin/heif-convert | awk '\$$2==\"=>\" && \$$3~/^\// {print \$$3}' | xargs -I{} cp -n {} /out/"
	chmod +x functions/transcode/bin/*

validate:
	sam validate

destroy:
	aws cloudformation delete-stack --stack-name $(STACK)

logs:
	sam logs --stack-name $(STACK) --tail

clean:
	rm -rf .aws-sam
