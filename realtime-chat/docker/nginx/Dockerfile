# Multi-stage Nginx + React SPA frontend + Round-Robin Go Backend Load Balancer
FROM node:22-alpine AS web-build
WORKDIR /web

COPY web/package.json web/package-lock.json ./
RUN npm ci

COPY web/ ./
RUN npm run build

FROM nginx:1.27-alpine
COPY --from=web-build /web/dist /usr/share/nginx/html
COPY docker/nginx/nginx.conf /etc/nginx/nginx.conf
EXPOSE 8080
