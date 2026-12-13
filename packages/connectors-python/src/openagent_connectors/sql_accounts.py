"""Optional PostgreSQL store for host-owned central connector bindings."""
from __future__ import annotations

from contextlib import asynccontextmanager
from typing import cast

import sqlalchemy as sa
from sqlalchemy.dialects.postgresql import JSONB, insert
from sqlalchemy.ext.asyncio import AsyncConnection, AsyncEngine

from .central import CentralConnection
from .runner import ConnectorError


class _Account:
    def __init__(self, db: AsyncConnection, table: sa.Table, origin: str, owner: str, catalog_id: str):
        self.db, self.table = db, table
        self.key = {"origin": origin, "owner_id": owner, "catalog_id": catalog_id}
        self.filter = sa.and_(*(table.c[name] == value for name, value in self.key.items()))

    async def load(self) -> CentralConnection | None:
        return cast(CentralConnection | None,
                    await self.db.scalar(sa.select(self.table.c.binding).where(self.filter)))

    async def save(self, connection: CentralConnection) -> None:
        statement = insert(self.table).values(**self.key, binding=dict(connection))
        await self.db.execute(statement.on_conflict_do_update(
            index_elements=[self.table.c[key] for key in self.key],
            set_={"binding": statement.excluded.binding},
        ))

    async def delete(self) -> None:
        await self.db.execute(sa.delete(self.table).where(self.filter))


class PostgresAccountStore:
    """The host chooses the database, schema and namespace for personal bindings."""

    def __init__(self, engine: AsyncEngine, *, origin: str, table_name: str, schema: str | None = None):
        self.engine, self.origin = engine, origin
        metadata = sa.MetaData(schema=schema)
        self.table = sa.Table(
            table_name, metadata,
            sa.Column("origin", sa.Text, primary_key=True),
            sa.Column("owner_id", sa.Text, primary_key=True),
            sa.Column("catalog_id", sa.Text, primary_key=True),
            sa.Column("binding", JSONB, nullable=False),
        )
        self.lock_namespace = "openagent:connector-account:" + self.table.fullname

    async def initialize(self) -> None:
        async with self.engine.begin() as db:
            await db.execute(sa.text("SELECT pg_advisory_xact_lock(hashtextextended(:name, 0))"),
                             {"name": self.lock_namespace})
            if self.table.schema is not None:
                await db.execute(sa.schema.CreateSchema(self.table.schema, if_not_exists=True))
            await db.run_sync(self.table.create, checkfirst=True)

    async def connections(self, owner: str) -> list[CentralConnection]:
        async with self.engine.connect() as db:
            rows = await db.scalars(sa.select(self.table.c.binding).where(
                self.table.c.origin == self.origin, self.table.c.owner_id == owner,
            ).order_by(self.table.c.catalog_id))
            return cast(list[CentralConnection], rows.all())

    @asynccontextmanager
    async def account(self, owner: str, catalog_id: str):
        async with self.engine.begin() as db:
            key = ":".join((self.lock_namespace, self.origin, owner, catalog_id))
            reserved = await db.scalar(sa.text("SELECT pg_try_advisory_xact_lock(hashtextextended(:name, 0))"),
                                       {"name": key})
            if reserved is not True:
                raise ConnectorError("busy")
            yield _Account(db, self.table, self.origin, owner, catalog_id)


def postgres_accounts(engine: AsyncEngine, *, executable: str, origin: str, identity_file: str,
                      trust_keys_file: str, product: str, name: str, table_name: str, recipient_namespace: str,
                      schema: str | None = None):
    """Use a stable service-local recipient alias without exposing host account identifiers."""
    from hashlib import sha256

    from .accounts import CentralAccountManager
    from .central import CentralConnectorClient, CentralRecipient

    client = CentralConnectorClient(executable, identity_file=identity_file, product=product, name=name,
                                    origin=origin, trust_keys_file=trust_keys_file)
    store = PostgresAccountStore(engine, origin=origin, table_name=table_name, schema=schema)

    def recipient(owner: str) -> CentralRecipient:
        workspace = recipient_namespace + "-" + sha256(owner.encode()).hexdigest()
        return CentralRecipient(workspace, "personal")

    return CentralAccountManager(client, store, recipient), store
