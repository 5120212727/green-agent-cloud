import { defineConfig } from "vite";
const proxy = {
  "/api/v1": process.env.GREEN_API_ORIGIN || "http://127.0.0.1:8080",
};
export default defineConfig({ server: { proxy }, preview: { proxy } });
