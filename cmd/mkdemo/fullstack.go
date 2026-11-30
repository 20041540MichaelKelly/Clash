package main

import "strings"

// The full-stack demo: a Next.js court-booking app for a sports club, with
// TypeScript business logic, node:test tests and Prisma migrations.

const fsPackage = `
{
  "name": "club-bookings",
  "private": true,
  "type": "module",
  "scripts": {
    "dev": "next dev",
    "test": "node --experimental-strip-types --test"
  },
  "dependencies": {
    "@prisma/client": "^6.0.0",
    "next": "^15.0.0",
    "react": "^19.0.0"
  }
}
`

const fsPricing = `
export type Court = 'indoor' | 'outdoor';

/** Hourly rates in cents. */
export const RATES: Record<Court, number> = { indoor: 2000, outdoor: 1200 };

/** Price of a booking in cents. */
export function bookingPrice(court: Court, hours: number, member: boolean): number {
  if (hours <= 0) return 0;
  let price = RATES[court] * hours;

  return Math.round(price);
}

export function formatPrice(cents: number): string {
  return '€' + (cents / 100).toFixed(2);
}

/** What the booking page shows. */
export function quote(court: Court, hours: number, member: boolean): string {
  const cents = bookingPrice(court, hours, member);

  return formatPrice(cents);
}
`

const fsPricingTest = `
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { quote } from './pricing.ts';

test('quote: one hour indoor', () => {
  assert.equal(quote('indoor', 1, false), '€20.00');
});
`

const fsSlots = `
export const OPEN_HOUR = 7;
export const CLOSE_HOUR = 22;

/** Is the club open at this hour (0-23)? */
export function isOpen(hour: number): boolean {
  return hour >= OPEN_HOUR && hour < CLOSE_HOUR;
}

/** Courts still free at an hour. */
export function slotsLeft(hour: number, booked: number, courts: number): number {
  if (!isOpen(hour)) return 0;
  return Math.max(0, courts - booked);
}
`

const fsDB = `
import { PrismaClient } from '@prisma/client';

export const prisma = new PrismaClient();
`

const fsMembers = `
import { prisma } from './db.ts';

export async function listMembers() {
  return prisma.member.findMany({ orderBy: { name: 'asc' } });
}
`

const fsRoute = `
import { NextResponse } from 'next/server';
import { prisma } from '@/lib/db';

export async function GET() {
  const bookings = await prisma.booking.findMany({ where: { cancelled: false } });
  return NextResponse.json(bookings);
}
`

const fsSchema = `
datasource db {
  provider = "sqlite"
  url      = env("DATABASE_URL")
}

generator client {
  provider = "prisma-client-js"
}

model Member {
  id        Int       @id @default(autoincrement())
  email     String    @unique
  name      String
  createdAt DateTime  @default(now())
  bookings  Booking[]
}

model Booking {
  id        Int      @id @default(autoincrement())
  court     String
  startsAt  DateTime
  hours     Int
  cancelled Boolean  @default(false)
  memberId  Int
  member    Member   @relation(fields: [memberId], references: [id])
}
`

const fsInit = `
-- CreateTable
CREATE TABLE "Member" (
    "id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    "email" TEXT NOT NULL,
    "name" TEXT NOT NULL,
    "createdAt" DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- CreateTable
CREATE TABLE "Booking" (
    "id" INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    "court" TEXT NOT NULL,
    "startsAt" DATETIME NOT NULL,
    "hours" INTEGER NOT NULL,
    "cancelled" BOOLEAN NOT NULL DEFAULT false,
    "memberId" INTEGER NOT NULL,
    CONSTRAINT "Booking_memberId_fkey" FOREIGN KEY ("memberId") REFERENCES "Member" ("id") ON DELETE RESTRICT ON UPDATE CASCADE
);

-- CreateIndex
CREATE UNIQUE INDEX "Member_email_key" ON "Member"("email");
`

func rep(s, old, new string) string {
	if !strings.Contains(s, old) {
		panic("demo edit target not found: " + old)
	}
	return strings.Replace(s, old, new, 1)
}

func fullstack() (map[string]string, []branch) {
	base := map[string]string{
		"package.json":                  fsPackage,
		"src/lib/pricing.ts":            fsPricing,
		"src/lib/pricing.test.ts":       fsPricingTest,
		"src/lib/slots.ts":              fsSlots,
		"src/lib/db.ts":                 fsDB,
		"src/lib/members.ts":            fsMembers,
		"src/app/api/bookings/route.ts": fsRoute,
		"prisma/schema.prisma":          fsSchema,
		"prisma/migrations/20261101090000_init/migration.sql": fsInit,
	}
	branches := []branch{
		// ---- TypeScript logic ----
		{"ana/member-discount", "Ana", "Members pay 20% less (CLUB-12)", map[string]string{
			"src/lib/pricing.ts": rep(fsPricing, "  let price = RATES[court] * hours;\n",
				"  let price = RATES[court] * hours;\n  if (member) price *= 0.8; // CLUB-12\n"),
		}},
		{"ben/member-quote", "Ben", "Show member price on the booking page (CLUB-12)", map[string]string{
			"src/lib/pricing.ts": rep(fsPricing, "  return formatPrice(cents);\n}",
				"  return formatPrice(member ? Math.round(cents * 0.8) : cents);\n}"),
		}},
		{"cara/winter-hours", "Cara", "Winter hours: close at 21:00", map[string]string{
			"src/lib/slots.ts": rep(fsSlots, "CLOSE_HOUR = 22", "CLOSE_HOUR = 21"),
			"src/lib/slots.test.ts": `
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { slotsLeft } from './slots.ts';

test('no bookings after closing', () => {
  assert.equal(slotsLeft(21, 0, 4), 0);
});
`,
		}},
		{"dev/floodlights", "Dev", "Floodlit evening slots", map[string]string{
			"src/lib/floodlights.ts": `
import { isOpen } from './slots.ts';

/** Evening slots that need the floodlights on. */
export function isFloodlit(hour: number): boolean {
  return hour >= 18 && isOpen(hour);
}
`,
			"src/lib/floodlights.test.ts": `
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { isFloodlit } from './floodlights.ts';

test('last slot of the day is floodlit', () => {
  assert.equal(isFloodlit(21), true);
});
`,
		}},
		{"eve/rename-is-open", "Eve", "Rename isOpen → isOpenAt", map[string]string{
			"src/lib/slots.ts": strings.ReplaceAll(fsSlots, "isOpen(", "isOpenAt("),
		}},
		{"finn/availability-api", "Finn", "Availability endpoint helper", map[string]string{
			"src/lib/availability.ts": `
import { isOpen, OPEN_HOUR } from './slots.ts';

/** Opening hours as a list, for the availability API. */
export function openHours(): number[] {
  const out: number[] = [];
  for (let h = OPEN_HOUR; h < 24; h++) if (isOpen(h)) out.push(h);
  return out;
}
`,
		}},
		// ---- Prisma ----
		{"gil/member-phone", "Gil", "Store member phone numbers", map[string]string{
			"prisma/schema.prisma": rep(fsSchema, "  createdAt DateTime  @default(now())\n",
				"  createdAt DateTime  @default(now())\n  phone     String?\n"),
			"prisma/migrations/20261120100000_member_phone/migration.sql": "-- AlterTable\nALTER TABLE \"Member\" ADD COLUMN \"phone\" TEXT;\n",
		}},
		{"hana/sms-reminders", "Hana", "SMS booking reminders", map[string]string{
			"prisma/schema.prisma": rep(fsSchema, "  id        Int       @id @default(autoincrement())\n  email",
				"  id        Int       @id @default(autoincrement())\n  phone     String?\n  smsOptIn  Boolean   @default(false)\n  email"),
			"prisma/migrations/20261121110000_sms_reminders/migration.sql": "-- AlterTable\nALTER TABLE \"Member\" ADD COLUMN \"phone\" TEXT;\nALTER TABLE \"Member\" ADD COLUMN \"smsOptIn\" BOOLEAN NOT NULL DEFAULT false;\n",
		}},
		{"ivan/full-name", "Ivan", "Rename Member.name → fullName", map[string]string{
			"prisma/schema.prisma": rep(fsSchema, "  name      String\n", "  fullName  String\n"),
			"prisma/migrations/20261122120000_full_name/migration.sql": "-- AlterTable\nALTER TABLE \"Member\" RENAME COLUMN \"name\" TO \"fullName\";\n",
			"src/lib/members.ts": rep(fsMembers, "orderBy: { name: 'asc' }", "orderBy: { fullName: 'asc' }"),
		}},
		{"jo/member-search", "Jo", "Search members by name", map[string]string{
			"prisma/schema.prisma": rep(fsSchema, "  bookings  Booking[]\n}", "  bookings  Booking[]\n\n  @@index([name])\n}"),
			"prisma/migrations/20261123130000_member_name_index/migration.sql": "-- CreateIndex\nCREATE INDEX \"Member_name_idx\" ON \"Member\"(\"name\");\n",
			"src/lib/search.ts": `
import { prisma } from './db.ts';

export async function searchMembers(q: string) {
  return prisma.member.findMany({ where: { name: { contains: q } }, take: 20 });
}
`,
		}},
	}
	return base, branches
}
