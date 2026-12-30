import {test} from 'node:test';
import assert from 'node:assert/strict';
import {clampToVisible, freePosition} from '../components/ui/graphBounds';

const size={width:180,height:100};
const visible={x:0,y:0,width:800,height:600};

test('a dragged node stays inside the visible area on every side', () => {
  assert.deepEqual(clampToVisible({x:5000,y:5000},size,visible),{x:620,y:500});
  assert.deepEqual(clampToVisible({x:-300,y:-300},size,{...visible,x:-100,y:-100}),{x:0,y:0});
  assert.deepEqual(clampToVisible({x:100,y:100},size,{...visible,x:200,y:300}),{x:200,y:300});
});

test('a position already in view is unchanged', () => {
  assert.deepEqual(clampToVisible({x:40,y:60},size,visible),{x:40,y:60});
});

test('a node larger than the area stays at the start edge', () => {
  assert.deepEqual(clampToVisible({x:90,y:90},{width:900,height:900},visible),{x:0,y:0});
});

const card={width:200,height:140};
const apart=(a:{x:number;y:number},b:{x:number;y:number})=>Math.abs(a.x-b.x)>=card.width+20||Math.abs(a.y-b.y)>=card.height+20;

test('new nodes fill the visible area without touching each other, then report that it is full', () => {
  const area={x:-40,y:30,width:900,height:560}, placed:{x:number;y:number;width:number;height:number}[]=[];
  for(let next=freePosition(area,card,placed);next;next=freePosition(area,card,placed)){
    assert.ok(next.x>=0&&next.y>=30&&next.x+200<=860&&next.y+140<=590,JSON.stringify(next));
    assert.deepEqual([next.x%20,next.y%20],[0,0]);
    assert.ok(placed.every(other=>apart(next!,other)),JSON.stringify([placed,next]));
    placed.push({...next,...card});
  }
  assert.ok(placed.length>=4,`${placed.length} nodes placed`);
  assert.equal(freePosition({x:0,y:0,width:100,height:100},card,[]),undefined);
});
