from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware
from routers import admin, galleries, proxy, stats, tags
from proxy_controller import start_worker

app = FastAPI(title="EH-Stash API")

app.add_middleware(
    CORSMiddleware,
    allow_origins=["*"],
    allow_credentials=True,
    allow_methods=["*"],
    allow_headers=["*"],
)

app.include_router(galleries.router)
app.include_router(stats.router)
app.include_router(admin.router)
app.include_router(proxy.router)
app.include_router(tags.router)


@app.on_event("startup")
def _startup():
    start_worker()


@app.get("/")
def root():
    return {"message": "EH-Stash API is running"}


@app.get("/healthz")
def healthz():
    # Liveness probe for Uptime Kuma and the deploy Verify step. Kept cheap
    # (no DB round-trip) so a slow/blocked pool can't mask a live process.
    return {"status": "ok"}
