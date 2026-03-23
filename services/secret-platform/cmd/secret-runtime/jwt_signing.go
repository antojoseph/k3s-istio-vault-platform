package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
)

func loadJWTSigningKey(path string) (*rsa.PrivateKey, *rsa.PublicKey, error) {
	keyBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read signing key: %w", err)
	}
	block, _ := pem.Decode(keyBytes)
	if block == nil {
		return nil, nil, errors.New("signing key missing PEM block")
	}
	if privateKey, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return privateKey, &privateKey.PublicKey, nil
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse private key: %w", err)
	}
	privateKey, ok := keyAny.(*rsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("signing key is not RSA")
	}
	return privateKey, &privateKey.PublicKey, nil
}

func randomTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
