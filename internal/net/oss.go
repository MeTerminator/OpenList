package net

import (
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

func NewOSSClientFor(s *model.Storage, endpoint, id, secret string, options ...oss.ClientOption) (*oss.Client, error) {
	if s.RequestClients != nil {
		options = append(options, oss.HTTPClient(s.RequestClients.HttpClient))
	}
	return NewOSSClient(endpoint, id, secret, options...)
}

func NewOSSClient(endpoint, accessKeyID, accessKeySecret string, options ...oss.ClientOption) (*oss.Client, error) {
	clientOptions := []oss.ClientOption{oss.HTTPClient(NewHttpClient())}
	clientOptions = append(clientOptions, options...)
	return oss.New(endpoint, accessKeyID, accessKeySecret, clientOptions...)
}
