package rpc

import "testing"

func TestTargetSpecSameDestination(t *testing.T) {
	baseS3 := func() TargetSpec {
		return TargetSpec{
			Type:      TargetS3,
			Endpoint:  "s3.example.com",
			Region:    "us-east-1",
			Bucket:    "backups",
			Prefix:    "prod/sites",
			AccessKey: "old-key",
			SecretKey: "old-secret",
			PathStyle: true,
		}
	}
	baseSFTP := func() TargetSpec {
		return TargetSpec{
			Type:     TargetSFTP,
			Host:     "nas.example.com",
			Port:     0,
			User:     "bk",
			Password: "old-password",
			Dir:      "/srv/backups",
			HostKey:  "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		}
	}

	cases := []struct {
		name string
		a    TargetSpec
		b    TargetSpec
		want bool
	}{
		{
			name: "s3 identical",
			a:    baseS3(),
			b:    baseS3(),
			want: true,
		},
		{
			name: "s3 default https port and endpoint case",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.Endpoint = "S3.Example.COM:443"
				return s
			}(),
			want: true,
		},
		{
			name: "s3 default http port when insecure",
			a: func() TargetSpec {
				s := baseS3()
				s.Insecure = true
				s.Endpoint = "minio.local"
				return s
			}(),
			b: func() TargetSpec {
				s := baseS3()
				s.Insecure = true
				s.Endpoint = "MINIO.LOCAL:80"
				return s
			}(),
			want: true,
		},
		{
			name: "s3 port 80 is not default when tls enabled",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.Endpoint = "s3.example.com:80"
				return s
			}(),
			want: false,
		},
		{
			name: "s3 port 443 is not default when insecure",
			a: func() TargetSpec {
				s := baseS3()
				s.Insecure = true
				return s
			}(),
			b: func() TargetSpec {
				s := baseS3()
				s.Insecure = true
				s.Endpoint = "s3.example.com:443"
				return s
			}(),
			want: false,
		},
		{
			name: "s3 credential rotation keeps destination",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.AccessKey = "new-key"
				s.SecretKey = "new-secret"
				return s
			}(),
			want: true,
		},
		{
			name: "s3 path style change",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.PathStyle = false
				return s
			}(),
			want: false,
		},
		{
			name: "s3 bucket change",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.Bucket = "other-backups"
				return s
			}(),
			want: false,
		},
		{
			name: "s3 prefix change",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.Prefix = "staging/sites"
				return s
			}(),
			want: false,
		},
		{
			name: "s3 region change",
			a:    baseS3(),
			b: func() TargetSpec {
				s := baseS3()
				s.Region = "eu-west-1"
				return s
			}(),
			want: false,
		},
		{
			name: "sftp port 0 equals 22 and host case-insensitive",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.Host = "NAS.Example.COM"
				s.Port = 22
				return s
			}(),
			want: true,
		},
		{
			name: "sftp credential and host key rotation keeps destination",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.Password = ""
				s.PrivateKey = "-----BEGIN OPENSSH PRIVATE KEY-----\n..."
				s.HostKey = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
				return s
			}(),
			want: true,
		},
		{
			name: "sftp non-default port change",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.Port = 2222
				return s
			}(),
			want: false,
		},
		{
			name: "sftp host change",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.Host = "other.example.com"
				return s
			}(),
			want: false,
		},
		{
			name: "sftp user change",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.User = "other"
				return s
			}(),
			want: false,
		},
		{
			name: "sftp dir change",
			a:    baseSFTP(),
			b: func() TargetSpec {
				s := baseSFTP()
				s.Dir = "/srv/other"
				return s
			}(),
			want: false,
		},
		{
			name: "different target types",
			a:    baseS3(),
			b:    baseSFTP(),
			want: false,
		},
		{
			name: "unknown target type",
			a:    TargetSpec{Type: "local"},
			b:    TargetSpec{Type: "local"},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.a.SameDestination(tc.b); got != tc.want {
				t.Fatalf("SameDestination() = %v, want %v", got, tc.want)
			}
		})
	}
}
