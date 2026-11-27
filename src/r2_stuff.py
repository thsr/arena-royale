import boto3
import os
from urllib.parse import quote, unquote, urlparse
from botocore.exceptions import ClientError
import requests


class R2Stuff:
    def __init__(self):
        self.bucket = os.environ['R2_ARCHIVE_BUCKET']
        self.folder = os.environ['R2_ARCHIVE_PREFIX'].strip('/')
        self.client = boto3.client(
            's3',
            endpoint_url=os.environ['R2_S3_API'],
            aws_access_key_id=os.environ['R2_KEY_ID'],
            aws_secret_access_key=os.environ['R2_SECRET'],
            region_name='auto'
        )

    def upload_to_r2(self, source_url, destination, headers=None):
        """destination folder and filename has to be specified"""
        f = requests.get(source_url, headers=headers, timeout=60)
        f.raise_for_status()
        self.client.put_object(
            Bucket=self.bucket,
            Key=destination, Body=f.content,
            ContentType=f.headers.get('Content-Type', 'application/octet-stream')
        )
        return self.get_url(destination)

    def upload_local_file_to_r2(self, file, destination, content_type=None):
        """destination folder and filename has to be specified"""
        self.client.upload_file(file, self.bucket, destination, ExtraArgs={'ContentType': content_type or 'application/octet-stream'})
        return self.get_url(destination)

    def check_if_file_exists(self, file):
        try:
            self.client.head_object(Bucket=self.bucket, Key=file)
            return True
        except ClientError as e:
            if e.response['Error']['Code'] in ('404', 'NoSuchKey', 'NotFound'):
                return False
            raise

    def get_url(self, file):
        return self.client.meta.endpoint_url.rstrip('/') + '/' + self.bucket + '/' + quote(file, safe='/')

    def download_props(self, props):
        for field in ('gcs_image_original_url', 'gcs_youtubedl_url', 'gcs_webm', 'gcs_webm_thumb'):
            if props.get(field):
                filename = unquote(urlparse(props[field]).path.rsplit('/', 1)[-1])
                file = '/'.join(filter(None, (self.folder, filename)))
                props[field] = self.client.generate_presigned_url(
                    'get_object',
                    Params={'Bucket': self.bucket, 'Key': file},
                    ExpiresIn=3600
                )
        return props


r2_stuff = R2Stuff()
