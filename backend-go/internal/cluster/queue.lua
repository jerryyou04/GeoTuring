-- One live waiting slot. Every fresh arrival either fills it or claims it
-- and reserves a game. Held tickets do not block new arrivals. The caller
-- creating the match owns it, so no chat or turn timer is stored here.
local ns = KEYS[1]
local op, me, game, requested = ARGV[1], cjson.decode(ARGV[2]), ARGV[3], ARGV[4]
local delay, grace = tonumber(ARGV[5]), tonumber(ARGV[6])
local time = redis.call('time')
local now = tonumber(time[1])*1000 + math.floor(tonumber(time[2])/1000)
local slot, held = ns..'waiting', ns..'held'
local function player(id) return ns..'player:'..id end
local function alive(id) return redis.call('exists',ns..'node:'..id)==1 end
local function result(action,t,other)
  return cjson.encode({Action=action,Ticket=t,Other=other})
end
local function clear(t)
  if redis.call('get',slot)==t.ID then redis.call('del',slot) end
  redis.call('zrem',held,t.ID)
  redis.call('del',player(t.ID))
end
local function read(id)
  if not id then return end
  local raw=redis.call('get',player(id))
  if not raw then return end
  local t=cjson.decode(raw)
  if (not t.Held and not alive(t.Owner)) or
     (t.Game and redis.call('exists',ns..'game:'..t.Game)==0) then
    clear(t)
    return
  end
  return t
end
local function wait(t)
  redis.call('set',player(t.ID),cjson.encode(t),'EX',15)
  redis.call('set',slot,t.ID,'EX',15)
  return result('waiting',t)
end
local function reserve(t)
  t.Game=game
  t.Owner=me.Owner
  local location=t.Location
  t.Location=nil
  redis.call('set',player(t.ID),cjson.encode(t),'EX',300)
  t.Location=location
end
if not alive(me.Owner) then return result('unavailable') end
local old=read(me.ID)
if me.Stale and (old or op=='resume' or requested~='') then return result('superseded') end
me.Stale=nil
local watching=op=='poll' or op=='leave' or op=='disconnect'
if watching and not old then return result('expired') end
if watching and old.Socket~=me.Socket then return result('superseded') end
if old and old.Game then
  if redis.call('get',ns..'game:'..old.Game)=='pending' then return result('pending') end
  if watching then return result('attach',old) end
  return result('resume',old)
end
if op=='resume' or requested~='' then
  if old then return result('newer_state') end
  local owner=redis.call('get',ns..'game:'..requested)
  if owner and owner~='pending' and alive(owner) then
    return result('resume',{Owner=owner,Game=requested})
  end
  return result('not_found')
end
if op=='disabled' then return result('ai_unavailable') end
if op=='disconnect' or op=='leave' then
  clear(old)
  if op=='disconnect' then
    old.Held=true
    redis.call('set',player(old.ID),cjson.encode(old),'PX',grace)
    redis.call('zadd',held,now+grace,old.ID)
    redis.call('zremrangebyscore',held,'-inf',now)
  end
  return result('left')
end
if op=='poll' then
  if old.Held then return result('superseded') end
  if not old.Fallback or old.Fallback>now then return wait(old) end
end
if old and op~='ai' then
  me.Location=old.Location
  me.Since=old.Since
  me.Fallback=old.Fallback
else
  if not me.Location then return result('location_required') end
  me.Since=now
  if delay>0 then me.Fallback=now+delay end
end
if old then clear(old) end
local other
if op~='ai' then
  other=read(redis.call('get',slot))
  if other and (other.Held or other.Game or other.ID==me.ID) then other=nil end
  if not other and (not me.Fallback or me.Fallback>now) then return wait(me) end
end
if other then
  redis.call('del',slot)
  reserve(other)
end
reserve(me)
-- A failed creator cannot leave a long-lived phantom game. Only the owner
-- can publish the route after reserving a local session and history slot.
redis.call('set',ns..'game:'..game,'pending','EX',6)
return result('create',me,other)
