package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"chat-app/internal/model"
	"chat-app/internal/repository"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var ErrUnauthorized = errors.New("用户名、密码或会话无效")
var ErrInvalid = errors.New("请求参数无效")
var ErrForbidden = errors.New("当前用户无权执行此操作")

type Auth struct {
	store  *repository.Store
	secret []byte
	expire time.Duration
}

func NewAuth(store *repository.Store, secret string, expire time.Duration) *Auth {
	return &Auth{store: store, secret: []byte(secret), expire: expire}
}

func (a *Auth) Register(ctx context.Context, username, email, password string) (model.User, error) {
	if len(password) < 8 || len(password) > 72 {
		return model.User{}, ErrInvalid
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return model.User{}, err
	}
	user := model.User{Username: username, Email: email, Password: string(hash), Nickname: username}
	err = a.store.CreateUser(ctx, &user)
	return user, err
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (a *Auth) Login(ctx context.Context, username, password, ip, userAgent string) (string, model.User, error) {
	user, err := a.store.FindUser(ctx, username)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", user, ErrUnauthorized
	}
	if err != nil {
		return "", user, err
	}
	if bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)) != nil {
		return "", user, ErrUnauthorized
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return "", user, err
	}
	now := time.Now()
	exp := jwt.NewNumericDate(now.Add(a.expire))
	claims := jwt.RegisteredClaims{
		Issuer: "imchat", Subject: strconv.FormatUint(uint64(user.ID), 10), ID: hex.EncodeToString(nonce[:]),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: exp,
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(a.secret)
	if err != nil {
		return "", user, err
	}
	agent := []rune(userAgent)
	if len(agent) > 255 {
		agent = agent[:255]
	}
	err = a.store.CreateSession(ctx, &model.UserSession{
		UserID: user.ID, Token: tokenHash(token), IP: ip, UserAgent: string(agent), ExpiresAt: exp.Time,
	})
	return token, user, err
}

func (a *Auth) Verify(ctx context.Context, raw string) (uint, time.Time, error) {
	var claims jwt.RegisteredClaims
	_, err := jwt.ParseWithClaims(raw, &claims, func(_ *jwt.Token) (any, error) { return a.secret, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("imchat"), jwt.WithExpirationRequired())
	if err != nil {
		return 0, time.Time{}, ErrUnauthorized
	}
	id, err := strconv.ParseUint(claims.Subject, 10, strconv.IntSize)
	if err != nil || id == 0 {
		return 0, time.Time{}, ErrUnauthorized
	}
	if err := a.store.SessionActive(ctx, uint(id), tokenHash(raw)); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, time.Time{}, ErrUnauthorized
		}
		return 0, time.Time{}, err
	}
	return uint(id), claims.ExpiresAt.Time, nil
}
